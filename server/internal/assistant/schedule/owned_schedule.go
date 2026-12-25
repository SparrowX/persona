package schedule

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

// ownedTaskID is the stable task identity for one module/owner key. A task is
// a reverse reference to that key, so concurrent creators in separate manager
// processes must produce the same id; the settings CAS merge then collapses
// the duplicate instead of forking the binding.
func ownedTaskID(moduleID, key string) string {
	sum := sha256.Sum256([]byte(moduleID + "\x00" + key))
	return "ot_" + hex.EncodeToString(sum[:8])
}

// taskOwner is the durable reverse reference from a scheduler task to the
// built-in module slot that owns it. The type stays unexported so the
// assistant schedule package's exported record surface does not grow; the
// exported fields still persist through encoding/json. Client projections
// never carry it.
type taskOwner struct {
	Module     string `json:"module"`
	Slot       string `json:"slot"`
	Key        string `json:"key"`
	Direction  string `json:"direction,omitempty"`
	Tenure     string `json:"tenure,omitempty"`
	Generation uint64 `json:"generation,omitempty"`
	// EventsFrom is the exact start of this enabled period, including for interval tasks.
	EventsFrom time.Time `json:"events_from,omitzero"`
}

// ErrOwnedTask is returned when a generic task API targets a module-owned
// task. The task is invisible to generic views, so callers treat it as absent.
var ErrOwnedTask = errors.New("task belongs to a module schedule slot")

// ErrOwnedSlotMissing means the live module consumer registration is gone.
var ErrOwnedSlotMissing = errors.New("module schedule slot consumer is not registered")

func (t Task) owned() bool { return t.Owner != nil && t.Owner.Key != "" }

// SetOwnedSlotResolver binds the core bridge that resolves the live consumer
// for an owned task. It is wired once by the composition root.
func (c *Component) SetOwnedSlotResolver(fn func(Task) (modapi.ScheduleConsumer, error)) {
	c.ownedSlotsMu.Lock()
	defer c.ownedSlotsMu.Unlock()
	c.ownedSlotResolver = fn
}

func (c *Component) ownedSlotConsumer(t Task) (modapi.ScheduleConsumer, error) {
	c.ownedSlotsMu.RLock()
	fn := c.ownedSlotResolver
	c.ownedSlotsMu.RUnlock()
	if fn == nil {
		return nil, ErrOwnedSlotMissing
	}
	return fn(t)
}

func ownerMatches(t Task, moduleID, key string) bool {
	return t.Owner != nil && t.Owner.Module == moduleID && t.Owner.Key == key
}

func (sc *Schedule) indexOwnedLocked(moduleID, key string) int {
	return slices.IndexFunc(sc.Tasks, func(t Task) bool { return ownerMatches(t, moduleID, key) })
}

// OwnedTask returns the reverse-bound task without exposing it to generic views.
func (c *Component) OwnedTask(ctx context.Context, moduleID, key string) (Task, bool, error) {
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return Task{}, false, err
	}
	defer sc.Mu.Unlock()
	i := sc.indexOwnedLocked(moduleID, key)
	if i < 0 {
		return Task{}, false, nil
	}
	return sc.Tasks[i], true, nil
}

// EnsureOwnedTask creates the dedicated task disabled, or returns the existing
// reverse binding. The caller (the module-scoped port) has already passed the
// manager/module boundary; the stored marker makes every later access exact.
func (c *Component) EnsureOwnedTask(ctx context.Context, moduleID string, spec modapi.OwnedTaskSpec) (Task, error) {
	if spec.Key == "" || spec.Slot == "" {
		return Task{}, fmt.Errorf("%w: missing owner key or slot", ErrOwnedTask)
	}
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return Task{}, err
	}
	defer sc.Mu.Unlock()
	if i := sc.indexOwnedLocked(moduleID, spec.Key); i >= 0 {
		return sc.Tasks[i], nil
	}
	now := c.scheduleNow().UTC()
	task := Task{
		ID:           ownedTaskID(moduleID, spec.Key),
		CreatedAt:    now,
		Title:        spec.Title,
		Repeat:       spec.Repeat,
		Time:         spec.Time,
		EveryMinutes: spec.EveryMinutes,
		Cron:         spec.Cron,
		Until:        spec.Until,
		Enabled:      false,
		Owner: &taskOwner{
			Module:     moduleID,
			Slot:       spec.Slot,
			Key:        spec.Key,
			Direction:  spec.Direction,
			Tenure:     spec.Tenure,
			Generation: 1,
		},
	}
	if task.Repeat == RepeatInterval && task.EveryMinutes > 0 {
		task.At = now.Add(time.Duration(task.EveryMinutes) * time.Minute)
	}
	sc.Tasks = append(sc.Tasks, task)
	if err := c.SaveScheduleLocked(sc, sc.Tasks, nil); err != nil {
		return Task{}, err
	}
	i := sc.indexOwnedLocked(moduleID, spec.Key)
	return sc.Tasks[i], nil
}

// SetOwnedTaskEnabled arms or disarms the exact reverse-bound task. Enabling
// re-arms from the current instant so disabled periods are never replayed.
func (c *Component) SetOwnedTaskEnabled(ctx context.Context, moduleID, key string, enabled bool) (Task, error) {
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return Task{}, err
	}
	defer sc.Mu.Unlock()
	i := sc.indexOwnedLocked(moduleID, key)
	if i < 0 {
		return Task{}, ErrOwnedTask
	}
	old := sc.Tasks[i]
	if old.Enabled == enabled {
		return old, nil
	}
	now := c.scheduleNow().UTC()
	next := old
	next.Enabled = enabled
	DisabledTransition(old, &next, now)
	if enabled {
		// Task copies share the owner pointer, so leave the previous snapshot intact.
		owner := *old.Owner
		owner.EventsFrom = now
		next.Owner = &owner
		Rearm(old, &next, now)
		if next.Repeat == RepeatInterval {
			next.At = now.Add(time.Duration(next.EveryMinutes) * time.Minute)
		}
	}
	sc.Tasks[i] = next
	if err := c.SaveScheduleLocked(sc, sc.Tasks, nil); err != nil {
		return Task{}, err
	}
	return sc.Tasks[i], nil
}

// RetireOwnedTask disables the task only when both owner key and task id match.
// It keeps the run history; the disabled task never fires and missed periods
// are not replayed on a later re-arm.
func (c *Component) RetireOwnedTask(ctx context.Context, moduleID, key string, taskID modapi.OwnedScheduleID) error {
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return err
	}
	defer sc.Mu.Unlock()
	i := sc.indexOwnedLocked(moduleID, key)
	if i < 0 {
		return ErrOwnedTask
	}
	if string(sc.Tasks[i].ID) != string(taskID) {
		return fmt.Errorf("%w: task identity mismatch", ErrOwnedTask)
	}
	if sc.Tasks[i].Enabled {
		now := c.scheduleNow().UTC()
		next := sc.Tasks[i]
		next.Enabled = false
		DisabledTransition(sc.Tasks[i], &next, now)
		sc.Tasks[i] = next
		if err := c.SaveScheduleLocked(sc, sc.Tasks, nil); err != nil {
			return err
		}
	}
	return nil
}

// RetireAllOwnedForModule disables every task owned by a module when it is
// unloaded. Each task is retired by its own exact key and id; run history is
// retained. The caller holds no schedule lock.
func (c *Component) RetireAllOwnedForModule(ctx context.Context, moduleID string) error {
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return err
	}
	changed := false
	now := c.scheduleNow().UTC()
	for i := range sc.Tasks {
		t := sc.Tasks[i]
		if t.Owner == nil || t.Owner.Module != moduleID || !t.Enabled {
			continue
		}
		next := t
		next.Enabled = false
		DisabledTransition(t, &next, now)
		sc.Tasks[i] = next
		changed = true
	}
	if !changed {
		sc.Mu.Unlock()
		return nil
	}
	err = c.SaveScheduleLocked(sc, sc.Tasks, nil)
	sc.Mu.Unlock()
	return err
}

// runOwnedSlotOnce dispatches an admitted occurrence to the live module
// consumer. It never starts an Agent session and never pushes a notification:
// the consumer owns admission and the ledger commit.
func (c *Component) runOwnedSlotOnce(t Task, due, now time.Time, manual, retried bool, dispatch *scheduledDispatchTracker) taskAttemptResult {
	baseCtx := c.host.RunCtx()
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	if dispatch != nil && dispatch.ctx != nil {
		baseCtx = dispatch.ctx
	}
	runAt := c.scheduleNow().UTC()
	if !now.IsZero() && runAt.Before(now.UTC()) {
		runAt = now.UTC()
	}
	runID := "run_" + randomHex(12)
	requestID := ""
	eventKey := ""
	if dispatch != nil {
		if dispatch.runID != "" {
			runID = dispatch.runID
		}
		requestID = dispatch.manualRequestID
		eventKey = dispatch.eventKey
	}
	run := ScheduleRun{
		ID:      runID,
		Kind:    t.Kind(),
		RefID:   t.ID,
		Title:   t.Label(),
		Due:     due.UTC(),
		At:      runAt,
		Manual:  manual,
		Retried: retried,
		Status:  RunOK,
		Of:      now.UTC(),
	}
	if !c.sched.Begin(t.ID) {
		return taskAttemptResult{task: t, run: run, err: c.SkipRun(run, ErrTaskBusy), handled: true}
	}
	defer c.sched.End(t.ID)

	if dispatch != nil {
		if err := dispatch.check(baseCtx); err != nil {
			return taskAttemptResult{task: t, run: run, err: err, handled: true}
		}
	}

	cur := t
	if sc, err := c.LockedSchedule(baseCtx); err == nil {
		if i := sc.IndexLocked(t.ID); i >= 0 {
			cur = sc.Tasks[i]
		} else {
			sc.Mu.Unlock()
			return c.settleOwnedSlot(cur, run, errOccurrenceCancelled, false)
		}
		sc.Mu.Unlock()
	}

	consumer, err := c.ownedSlotConsumer(cur)
	if err != nil {
		// A withdrawn registration (module unloaded) is a quiet skip, not a
		// failure alert or a retry: the lifecycle sweep disables the task.
		quiet := errors.Is(err, ErrOwnedSlotMissing) || errors.Is(err, modapi.ErrScheduleUnavailable)
		return c.settleOwnedSlot(cur, run, err, quiet)
	}
	if dispatch != nil {
		if err := dispatch.check(baseCtx); err != nil {
			return taskAttemptResult{task: cur, run: run, err: err, handled: true}
		}
	}
	occurrence := modapi.ScheduleOccurrence{
		OwnerKey:  cur.Owner.Key,
		TaskID:    modapi.OwnedScheduleID(cur.ID),
		RunID:     modapi.ScheduleRunID(run.ID),
		RequestID: modapi.ManualRequestID(requestID),
		EventKey:  eventKey,
	}
	if cur.scriptMode() {
		return c.runOwnedScriptSlot(cur, run, manual, dispatch, consumer, occurrence)
	}
	err = consumer.DispatchSchedule(baseCtx, occurrence)
	if errors.Is(err, modapi.ErrScheduleNotEligible) {
		// Ineligible: settle as a quiet skip so no prompt, answer or notification is produced.
		run.Status = RunSkipped
		run.Phase = assistantwire.ScheduleSkipped
		return c.settleOwnedSlot(cur, run, err, true)
	}
	return c.settleOwnedSlot(cur, run, err, false)
}

func (c *Component) settleOwnedSlot(t Task, run ScheduleRun, err error, skipped bool) taskAttemptResult {
	completedAt := c.scheduleNow().UTC()
	if err == nil {
		run.Status = RunOK
		run.Phase = assistantwire.ScheduleSucceeded
		run.CompletedAt = completedAt
		run.Error = ""
	} else if skipped {
		run.Status = RunSkipped
		run.Phase = assistantwire.ScheduleSkipped
		run.CompletedAt = completedAt
		run.Error = ""
	} else {
		run.Status = RunFailed
		run.Phase = assistantwire.ScheduleFailed
		run.CompletedAt = completedAt
		run.Error = err.Error()
	}
	c.recordDispatchRun(run)
	if skipped {
		// A quiet skip is a settled outcome, not an execution error: the caller
		// must not retry, alert or start a session for an ineligible occurrence.
		return taskAttemptResult{task: t, run: run, err: nil, handled: true}
	}
	return taskAttemptResult{task: t, run: run, err: err, unknown: run.DeliveryUnknown, handled: true}
}
