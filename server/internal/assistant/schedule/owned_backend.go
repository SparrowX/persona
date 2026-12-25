package schedule

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/schedulebackoff"
	"github.com/nwverse/persona/server/internal/modapi"
)

// OwnedLifecycle is the runtime generation and commit-boundary surface the
// owned-task bridge needs. *modruntime.Runtime implements it without this
// package importing modruntime, which keeps the test dependency graph acyclic.
type OwnedLifecycle interface {
	CommitReadLock()
	CommitReadUnlock()
	// OwnedActivation is the module's live activation epoch (0 when absent).
	OwnedActivation(moduleID string) uint64
	// OwnedModuleLoaded reports the module in the current generation.
	OwnedModuleLoaded(moduleID string) bool
	// OwnedScheduleConsumer returns the live registration for a declared slot.
	OwnedScheduleConsumer(moduleID, slot string) (modapi.ScheduleConsumer, bool)
}

// OwnedDirectionReader resolves the authoritative workspace projection for a
// direction id. The root service's workspace port implements it.
type OwnedDirectionReader interface {
	Direction(ctx context.Context, id modapi.WorkspaceDirectionID) (modapi.WorkspaceDirection, error)
}

// OwnedServices are the root-owned collaborators the bridge calls. The fields
// are unexported so the package adds no exported-field record; build it with
// NewOwnedServices.
type OwnedServices struct {
	schedule   func() *Component
	runtime    OwnedLifecycle
	directions OwnedDirectionReader
}

// NewOwnedServices builds the owned-task bridge collaborators from the root
// Service.
func NewOwnedServices(sched func() *Component, runtime OwnedLifecycle, directions OwnedDirectionReader) OwnedServices {
	return OwnedServices{schedule: sched, runtime: runtime, directions: directions}
}

// OwnedScheduleBackend adapts the schedule component to the manager-wide
// ScheduleBackend port. It is the only core bridge between module policy and
// the durable task list; generic task routes never reach it.
type OwnedScheduleBackend struct{ svc OwnedServices }

// NewOwnedScheduleBackend builds the manager-wide owned-task backend.
func NewOwnedScheduleBackend(svc OwnedServices) modapi.ScheduleBackend {
	return OwnedScheduleBackend{svc: svc}
}

func (b OwnedScheduleBackend) project(moduleID string, t Task) (modapi.OwnedSchedule, error) {
	if t.Owner == nil || t.Owner.Module != moduleID {
		return modapi.OwnedSchedule{}, modapi.ErrScheduleNotEligible
	}
	snap := b.svc.runtime
	if !snap.OwnedModuleLoaded(moduleID) {
		return modapi.OwnedSchedule{}, modapi.ErrScheduleUnavailable
	}
	activation := snap.OwnedActivation(moduleID)
	if activation == 0 {
		return modapi.OwnedSchedule{}, modapi.ErrScheduleUnavailable
	}
	consumer, live := snap.OwnedScheduleConsumer(moduleID, t.Owner.Slot)
	approved := live && consumer != nil
	var event string
	var since time.Time
	if approved && t.Enabled && t.Script != nil && t.Script.EventSource != "" {
		event = b.svc.schedule().grantedOwnedEvent(t)
		if event != "" {
			since = t.Script.Approval.ApprovedAt
			if t.CreatedAt.After(since) {
				since = t.CreatedAt
			}
			if t.Owner.EventsFrom.After(since) {
				since = t.Owner.EventsFrom
			}
		}
	}
	return modapi.OwnedSchedule{
		GrantedEvent: event,
		EventSince:   since,
		OwnerKey:     t.Owner.Key,
		TaskID:       modapi.OwnedScheduleID(t.ID),
		Generation:   t.Owner.Generation,
		Activation:   activation,
		Enabled:      t.Enabled,
		Approved:     approved,
		Collector:    b.svc.schedule().collectorGrant(t),
	}, nil
}

func (b OwnedScheduleBackend) EnsureOwnedTask(ctx context.Context, moduleID modapi.ModuleID, spec modapi.OwnedTaskSpec) (modapi.OwnedSchedule, error) {
	t, err := b.svc.schedule().EnsureOwnedTask(ctx, string(moduleID), spec)
	if err != nil {
		return modapi.OwnedSchedule{}, err
	}
	return b.project(string(moduleID), t)
}

func (b OwnedScheduleBackend) InspectOwnedTask(ctx context.Context, moduleID modapi.ModuleID, ownerKey string) (modapi.OwnedSchedule, error) {
	t, ok, err := b.svc.schedule().OwnedTask(ctx, string(moduleID), ownerKey)
	if err != nil {
		return modapi.OwnedSchedule{}, err
	}
	if !ok {
		return modapi.OwnedSchedule{}, modapi.ErrScheduleNotEligible
	}
	current, err := b.project(string(moduleID), t)
	if err != nil {
		return modapi.OwnedSchedule{}, err
	}
	current.LastAttemptAt = t.LastRun
	if current.Enabled && current.Approved {
		scheduler := b.svc.schedule()
		now, loc := scheduler.scheduleNow(), scheduler.location(ctx)
		if t.NextRunActive(now, loc, false) {
			current.NextRunAt = schedulebackoff.ClampNext(true, t.Next(now, loc), t.FailureBackoffUntil, now)
		}
	}
	return current, nil
}

func (b OwnedScheduleBackend) SetOwnedTaskEnabled(ctx context.Context, moduleID modapi.ModuleID, ownerKey string, enabled bool) (modapi.OwnedSchedule, error) {
	t, err := b.svc.schedule().SetOwnedTaskEnabled(ctx, string(moduleID), ownerKey, enabled)
	if err != nil {
		return modapi.OwnedSchedule{}, err
	}
	return b.project(string(moduleID), t)
}

func (b OwnedScheduleBackend) RetireOwnedTask(ctx context.Context, moduleID modapi.ModuleID, ownerKey string, taskID modapi.OwnedScheduleID) error {
	return b.svc.schedule().RetireOwnedTask(ctx, string(moduleID), ownerKey, taskID)
}

func (b OwnedScheduleBackend) AuthorizeOwnedCollector(ctx context.Context, moduleID modapi.ModuleID, ownerKey string, spec modapi.CollectorSpec) (modapi.OwnedSchedule, error) {
	t, err := b.svc.schedule().AuthorizeOwnedScript(ctx, string(moduleID), ownerKey, spec)
	if err != nil {
		return modapi.OwnedSchedule{}, err
	}
	return b.project(string(moduleID), t)
}

func (b OwnedScheduleBackend) RunOwnedManual(ctx context.Context, moduleID modapi.ModuleID, ownerKey, requestID string) (modapi.OwnedManualRun, error) {
	return b.svc.schedule().RunOwnedManual(ctx, string(moduleID), ownerKey, requestID)
}

func (b OwnedScheduleBackend) RunOwnedEvent(ctx context.Context, moduleID modapi.ModuleID, ownerKey, eventKey, eventName string, mergedAt time.Time) (modapi.OwnedEventRun, error) {
	mid := string(moduleID)
	// Fail closed before touching the durable task list: a disabled or unloaded
	// module receives no event callback and no write.
	if !b.svc.runtime.OwnedModuleLoaded(mid) || b.svc.runtime.OwnedActivation(mid) == 0 {
		return modapi.OwnedEventRun{}, modapi.ErrScheduleUnavailable
	}
	return b.svc.schedule().RunOwnedEvent(ctx, mid, ownerKey, eventKey, eventName, mergedAt)
}

// OwnedRecordBackend wraps the module record engine with the host commit
// fence. Ownership batches hold the runtime lifecycle read lock for the whole
// transaction, so a tenure end or module unload cannot swap state between the
// boundary check and the atomic commit.
type OwnedRecordBackend struct {
	svc   OwnedServices
	inner modapi.RecordBackend
}

// NewOwnedRecordBackend wraps inner with the ownership fence.
func NewOwnedRecordBackend(svc OwnedServices, inner modapi.RecordBackend) modapi.RecordBackend {
	return &OwnedRecordBackend{svc: svc, inner: inner}
}

func (b *OwnedRecordBackend) GetRecords(ctx context.Context, space modapi.RecordSpace, query modapi.RecordGetQuery) (modapi.RecordGetResult, error) {
	return b.inner.GetRecords(ctx, space, query)
}

func (b *OwnedRecordBackend) ScanRecords(ctx context.Context, space modapi.RecordSpace, query modapi.RecordScanQuery) (modapi.RecordScanResult, error) {
	return b.inner.ScanRecords(ctx, space, query)
}

func (b *OwnedRecordBackend) CommitRecords(ctx context.Context, space modapi.RecordSpace, batch modapi.RecordCommitRequest) (modapi.RecordCommitResult, error) {
	if batch.Ownership != nil {
		b.svc.runtime.CommitReadLock()
		defer b.svc.runtime.CommitReadUnlock()
		if err := b.validateOwnershipFence(ctx, space.ModuleID, batch.Ownership); err != nil {
			return modapi.RecordCommitResult{}, err
		}
	}
	return b.inner.CommitRecords(ctx, space, batch)
}

// validateOwnershipFence re-reads every authority at the commit boundary: the
// module activation epoch, the exact reverse-bound task and generation, the
// live slot registration, and the authoritative active direction tenure.
func (b *OwnedRecordBackend) validateOwnershipFence(ctx context.Context, moduleID modapi.ModuleID, fence *modapi.RecordOwnershipFence) error {
	if fence == nil {
		return nil
	}
	mid := string(moduleID)
	if !b.svc.runtime.OwnedModuleLoaded(mid) {
		return modapi.ErrScheduleUnavailable
	}
	activation := b.svc.runtime.OwnedActivation(mid)
	if activation == 0 || activation != fence.Activation {
		return modapi.ErrScheduleNotEligible
	}
	task, ok, err := b.svc.schedule().OwnedTask(ctx, mid, fence.OwnerKey)
	if err != nil {
		return err
	}
	if !ok || task.Owner == nil {
		return modapi.ErrScheduleNotEligible
	}
	owner := task.Owner
	if string(task.ID) != string(fence.TaskID) || owner.Key != fence.OwnerKey ||
		owner.Module != mid || owner.Generation != fence.Generation || owner.Tenure != string(fence.TenureID) ||
		!task.Enabled {
		return modapi.ErrScheduleNotEligible
	}
	if _, live := b.svc.runtime.OwnedScheduleConsumer(mid, owner.Slot); !live {
		return modapi.ErrScheduleUnavailable
	}
	if owner.Direction == "" {
		return modapi.ErrScheduleNotEligible
	}
	dir, err := b.svc.directions.Direction(ctx, modapi.WorkspaceDirectionID(owner.Direction))
	if err != nil {
		return modapi.ErrScheduleNotEligible
	}
	if dir.ID != modapi.WorkspaceDirectionID(owner.Direction) || !dir.EndedAt.IsZero() ||
		dir.TenureID != fence.TenureID || dir.TenureID == "" {
		return modapi.ErrScheduleNotEligible
	}
	return nil
}

// RetireRemovedOwnedModules builds the after-publish hook that retires every
// owned task of each module id removed by the hot switch. The runtime computes
// the removed ids from its before/after generations and passes them after the
// module's jobs are joined, so no consumer can re-arm a retired task. A later
// re-enable reconciles and re-arms without replaying disabled periods.
func RetireRemovedOwnedModules(ctx context.Context, sched func() *Component, logf func(string, ...any)) func(removed []string) {
	return func(removed []string) {
		for _, id := range removed {
			if err := sched().RetireAllOwnedForModule(ctx, id); err != nil {
				logf("retire owned schedules for unloaded module %s: %v", id, err)
			}
		}
	}
}
