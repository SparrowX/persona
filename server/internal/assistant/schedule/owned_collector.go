package schedule

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// ownedConsumerName is the immutable script consumer identity for a module
// slot. It is the same name the owner grant binds and is never chosen by the
// request that starts a run.
func ownedConsumerName(moduleID, slot string) string {
	return moduleID + "/" + slot
}

// collectorGrant projects only the approved execution facts a module needs to
// decide manual availability. The grant digest, source and directory stay in
// the manager. A stale or unapproved task projects as not approved.
func (c *Component) collectorGrant(t Task) modapi.CollectorGrant {
	if t.Owner == nil || !t.scriptMode() || t.Script == nil || t.Script.Approval == nil {
		return modapi.CollectorGrant{}
	}
	consumer := ownedConsumerName(t.Owner.Module, t.Owner.Slot)
	if t.Script.Owner != t.Owner.Key || t.Script.Consumer != consumer ||
		t.Script.Generation != t.Owner.Generation {
		return modapi.CollectorGrant{}
	}
	scope, ok := c.scriptScopeFor(t)
	if !ok {
		return modapi.CollectorGrant{}
	}
	grant, ok := parseScriptGrant(t.Script.Approval.Digest)
	if !ok || !grant.matches(scope) {
		return modapi.CollectorGrant{}
	}
	return modapi.CollectorGrant{
		Approved:    true,
		AllowManual: scope.AllowManual,
		MachineID:   scope.Program.MachineID,
		Consumer:    consumer,
		Generation:  scope.Generation,
	}
}

// AuthorizeOwnedScript presents the owner-only immutable review card for the
// module-owned collector and binds the decision digest to the exact owned
// task. The caller cannot supply source, args, a digest or another consumer.
func (c *Component) AuthorizeOwnedScript(ctx context.Context, moduleID, ownerKey string, spec modapi.CollectorSpec) (Task, error) {
	if c.host == nil {
		return Task{}, errUnsupportedTaskMode
	}
	if strings.TrimSpace(ownerKey) == "" || spec.Program.Source == "" {
		return Task{}, errScriptApprovalRequired
	}
	if spec.EventSource != "" && !proto.ValidScriptEventSource(spec.EventSource) {
		return Task{}, errScriptApprovalRequired
	}
	program := spec.Program
	program.Args = slices.Clone(program.Args)
	if program.Output == "" {
		program.Output = proto.ScriptJSON
	}
	// The pinned executor is the manager's configured machine unless the
	// trusted module names one explicitly. No request path can select it.
	machine := strings.TrimSpace(string(spec.MachineID))
	if machine == "" {
		machine = strings.TrimSpace(c.host.SettingsMachineID(ctx))
	}
	if machine == "" || !c.scriptCapableOn(machine) {
		return Task{}, errScriptNodeUnsupported
	}
	// The pinned executor is the reviewed program's machine; bind both
	// fields to the same value so the scope cannot name one node and the task
	// another.
	program.MachineID = wireids.MachineID(machine)
	directory := strings.TrimSpace(spec.Directory)
	if directory == "" {
		directory = program.Directory
	}
	program.Directory = directory
	if !program.Valid() {
		return Task{}, errScriptApprovalRequired
	}

	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return Task{}, err
	}
	i := sc.indexOwnedLocked(moduleID, ownerKey)
	if i < 0 {
		sc.Mu.Unlock()
		return Task{}, ErrOwnedTask
	}
	prev := sc.Tasks[i]
	if prev.Owner == nil || prev.Owner.Module != moduleID || prev.Owner.Key != ownerKey ||
		prev.Owner.Slot == "" {
		sc.Mu.Unlock()
		return Task{}, ErrOwnedTask
	}
	draft := prev
	draft.Mode = proto.TaskModeScript
	draft.ExecutionMachineID = machine
	draft.Cwd = directory
	draft.Script = &proto.ScheduledScriptSpec{
		Program:     program,
		Owner:       ownerKey,
		Consumer:    ownedConsumerName(moduleID, prev.Owner.Slot),
		AllowManual: spec.AllowManual,
		EventSource: spec.EventSource,
		Generation:  prev.Owner.Generation,
	}
	if err := checkScriptTask(&draft); err != nil {
		sc.Mu.Unlock()
		return Task{}, err
	}
	if program.Output == proto.ScriptJSON {
		if _, err := c.ownedSlotConsumer(prev); err != nil {
			sc.Mu.Unlock()
			return Task{}, err
		}
	}
	scope, ok := c.scriptScopeFor(draft)
	if !ok {
		sc.Mu.Unlock()
		return Task{}, errScriptApprovalRequired
	}
	sc.Mu.Unlock()

	now := c.scheduleNow().UTC()
	waitFor := c.host.SettingCardWait()
	if waitFor <= 0 {
		waitFor = defaultScriptCardWait
	}
	cardID := "ix_" + randomHex(6)
	expiresAt := now.Add(waitFor)
	challenge, ok := prepareScriptReview(scope, cardID, expiresAt)
	if !ok {
		return Task{}, errScriptApprovalRequired
	}
	summary := i18n.T(c.host.Lang(ctx), "assistant-schedule.script_review_summary", i18n.Args{
		"title":     draft.LabelIn(c.host.Lang(ctx)),
		"machine":   machine,
		"directory": directory,
		"output":    program.Output,
	})
	answer, err := c.host.Ask(ctx, proto.Interaction{
		ID:            cardID,
		MachineID:     spec.CallerMachine,
		SessionID:     spec.CallerSession,
		Kind:          proto.IxPermission,
		ToolName:      proto.ScheduledScriptApprovalTool,
		ToolInput:     challenge.review,
		SessionTitle:  "Persona",
		DecisionClass: proto.DecisionInPerson,
		OwnerProposal: true,
		Summary:       summary,
		CreatedAt:     now,
		ExpiresAt:     expiresAt,
	})
	if err != nil {
		return Task{}, err
	}
	decisionAt := c.scheduleNow().UTC()
	grant, ok := challenge.approve(cardID, answer, decisionAt)
	if !ok {
		return Task{}, errScriptApprovalRequired
	}
	draft.Script.Approval = &proto.ScheduledScriptApproval{
		Digest:     grant.hex(),
		CardID:     wireids.InteractionID(cardID),
		ApprovedAt: decisionAt,
	}
	// Bind the event trigger to the authorization window. Tasks enabled before
	// this source existed keep a zero EventsFrom, and an unchanged enabled
	// state never runs SetOwnedTaskEnabled to arm it. Seed the boundary at the
	// decision instant so the reapproval is effective immediately while older
	// merges stay excluded. A boundary already present (normal enable period)
	// is preserved. Copy the owner pointer to leave the prior snapshot intact.
	if draft.Enabled && draft.Script.EventSource != "" && draft.Owner != nil && draft.Owner.EventsFrom.IsZero() {
		owner := *draft.Owner
		owner.EventsFrom = decisionAt
		draft.Owner = &owner
	}

	sc, err = c.LockedSchedule(ctx)
	if err != nil {
		return Task{}, err
	}
	j := sc.indexOwnedLocked(moduleID, ownerKey)
	if j < 0 {
		sc.Mu.Unlock()
		return Task{}, ErrOwnedTask
	}
	current := sc.Tasks[j]
	if current.ID != prev.ID || current.Owner == nil || current.Owner.Generation != prev.Owner.Generation {
		sc.Mu.Unlock()
		return Task{}, ErrScheduleCASConflict
	}
	tasks := slices.Clone(sc.Tasks)
	tasks[j] = draft
	if err := c.SaveLocked(sc, tasks); err != nil {
		sc.Mu.Unlock()
		return Task{}, err
	}
	sc.Mu.Unlock()
	c.BroadcastSchedule()
	return draft, nil
}

// validManualRequestID bounds the module-supplied admission identity. It is
// an opaque idempotency key, never a task, script or destination selector.
func validManualRequestID(id string) bool {
	if id == "" || len(id) > 256 {
		return false
	}
	for _, r := range id {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// validEventKey bounds the module-derived event admission identity. It is an
// opaque idempotency key, never a task, script, event name or destination.
func validEventKey(key string) bool {
	if key == "" || len(key) > 256 {
		return false
	}
	for _, r := range key {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// ownedRunID derives one stable scheduler run id from the durable request
// identity so a retried admission redelivers the same artifact occurrence.
func ownedRunID(moduleID, ownerKey, requestID string) string {
	sum := sha256.Sum256([]byte(moduleID + "\x00" + ownerKey + "\x00" + requestID))
	return "run_" + hex.EncodeToString(sum[:8])
}

// RunOwnedManual starts one on-demand owned occurrence without advancing the
// schedule cursor. The slot consumer owns admission and the ledger commit;
// the scheduler owns mutual exclusion and run history.
func (c *Component) RunOwnedManual(ctx context.Context, moduleID, ownerKey, requestID string) (modapi.OwnedManualRun, error) {
	if !validManualRequestID(requestID) {
		return modapi.OwnedManualRun{}, errScriptApprovalRequired
	}
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return modapi.OwnedManualRun{}, err
	}
	i := sc.indexOwnedLocked(moduleID, ownerKey)
	if i < 0 {
		sc.Mu.Unlock()
		return modapi.OwnedManualRun{}, ErrOwnedTask
	}
	t := sc.Tasks[i]
	if !t.scriptMode() || t.Script == nil || t.Script.Approval == nil {
		sc.Mu.Unlock()
		return modapi.OwnedManualRun{}, errScriptApprovalRequired
	}
	if !t.Script.AllowManual {
		sc.Mu.Unlock()
		return modapi.OwnedManualRun{}, errScriptManualDenied
	}
	now := c.scheduleNow().UTC()
	tasks := slices.Clone(sc.Tasks)
	tasks[i].startManual(now)
	if err := c.SaveLocked(sc, tasks); err != nil {
		sc.Mu.Unlock()
		return modapi.OwnedManualRun{}, wrapScheduleSaveErr(err)
	}
	sc.Mu.Unlock()

	runID := ownedRunID(moduleID, ownerKey, requestID)
	tracker := &scheduledDispatchTracker{
		ctx:             c.host.RunCtx(),
		occurrence:      now,
		manualRequestID: requestID,
		runID:           runID,
	}
	res := c.runOwnedSlotOnce(tasks[i], now, now, true, false, tracker)
	out := modapi.OwnedManualRun{RunID: modapi.ScheduleRunID(runID), Unknown: res.unknown}
	if errors.Is(res.err, ErrTaskBusy) {
		return out, modapi.ErrOwnedRunBusy
	}
	if res.err != nil {
		return out, res.err
	}
	return out, nil
}

// RunOwnedEvent starts one event-triggered owned occurrence without advancing
// the schedule cursor. Authority comes solely from the independently approved
// event source and the current enabled period; AllowManual and slot
// registration never authorize it. The slot consumer owns admission and the
// ledger commit; the scheduler owns mutual exclusion and run history.
func (c *Component) RunOwnedEvent(ctx context.Context, moduleID, ownerKey, eventKey, eventName string, mergedAt time.Time) (modapi.OwnedEventRun, error) {
	if !validEventKey(eventKey) || eventName == "" || mergedAt.IsZero() {
		return modapi.OwnedEventRun{}, errScriptApprovalRequired
	}
	sc, err := c.LockedSchedule(ctx)
	if err != nil {
		return modapi.OwnedEventRun{}, err
	}
	i := sc.indexOwnedLocked(moduleID, ownerKey)
	if i < 0 {
		sc.Mu.Unlock()
		return modapi.OwnedEventRun{}, ErrOwnedTask
	}
	t := sc.Tasks[i]
	// Recheck the immutable event grant under the task lock. A manual approval,
	// a generic script approval or a live slot registration cannot satisfy it.
	if granted := c.grantedOwnedEvent(t); granted != eventName {
		sc.Mu.Unlock()
		return modapi.OwnedEventRun{}, errScriptApprovalRequired
	}
	if t.Owner.EventsFrom.IsZero() || mergedAt.Before(t.Owner.EventsFrom) {
		// The delivery predates the current enabled period; disabled windows are
		// never replayed.
		sc.Mu.Unlock()
		return modapi.OwnedEventRun{}, errScriptApprovalRequired
	}
	now := c.scheduleNow().UTC()
	tasks := slices.Clone(sc.Tasks)
	tasks[i].startManual(now)
	if err := c.SaveLocked(sc, tasks); err != nil {
		sc.Mu.Unlock()
		return modapi.OwnedEventRun{}, wrapScheduleSaveErr(err)
	}
	sc.Mu.Unlock()

	runID := ownedRunID(moduleID, ownerKey, eventKey)
	tracker := &scheduledDispatchTracker{
		ctx:        c.host.RunCtx(),
		occurrence: now,
		eventKey:   eventKey,
		eventName:  eventName,
		runID:      runID,
	}
	res := c.runOwnedSlotOnce(tasks[i], now, now, false, false, tracker)
	out := modapi.OwnedEventRun{RunID: modapi.ScheduleRunID(runID), Unknown: res.unknown}
	if errors.Is(res.err, ErrTaskBusy) {
		return out, modapi.ErrOwnedRunBusy
	}
	if res.err != nil {
		return out, res.err
	}
	return out, nil
}

// runOwnedScriptSlot executes the approved collector on the pinned node, then
// hands its artifact to the module consumer. The module's pre-execution
// DispatchSchedule admission runs first so a revoked or stale tenure never
// reaches the node.
func (c *Component) runOwnedScriptSlot(cur Task, run ScheduleRun, manual bool, dispatch *scheduledDispatchTracker,
	consumer modapi.ScheduleConsumer, occurrence modapi.ScheduleOccurrence) taskAttemptResult {
	baseCtx := c.host.RunCtx()
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	if dispatch != nil && dispatch.ctx != nil {
		baseCtx = dispatch.ctx
	}
	settle := func(err error, unknown bool) taskAttemptResult {
		run.DeliveryUnknown = unknown
		return c.settleOwnedSlot(cur, run, err, false)
	}

	if err := checkScriptTask(&cur); err != nil {
		return settle(err, false)
	}
	event := occurrence.EventKey != ""
	eventName := ""
	if event && dispatch != nil {
		eventName = dispatch.eventName
	}
	machine := cur.ExecutionMachineID
	run.MachineID = machine
	if manual && !cur.Script.AllowManual {
		return settle(errScriptManualDenied, false)
	}
	if event && (eventName == "" || c.grantedOwnedEvent(cur) != eventName) {
		// The grant is independently rechecked at execution time; a manual
		// approval or slot registration can never authorize an event run.
		return settle(errScriptApprovalRequired, false)
	}
	if cur.Script.Approval == nil {
		return settle(errScriptApprovalRequired, false)
	}
	grant, ok := parseScriptGrant(cur.Script.Approval.Digest)
	if !ok {
		return settle(errScriptApprovalRequired, false)
	}
	scope, ok := c.scriptScopeFor(cur)
	if !ok {
		return settle(errScriptApprovalRequired, false)
	}
	device, found, devErr := c.lookupDevice(baseCtx, machine)
	if devErr != nil {
		return settle(deviceInventoryErr(devErr), false)
	}
	if !found || !device.Online {
		return settle(i18n.Err("assistant-schedule.execution_offline"), false)
	}
	if !c.scriptCapableOn(machine) {
		return settle(errScriptNodeUnsupported, false)
	}
	program, ok := grant.program(scope, machine, true, manual)
	if !ok {
		return settle(errScriptApprovalRequired, false)
	}

	// Module admission and the accepted->execution transition happen before
	// any node RPC. A stale authority settles as a quiet skip for scheduled
	// ticks; a manual or event request must surface the rejection so its durable
	// admission record can be closed instead of appearing committed.
	admitErr := consumer.DispatchSchedule(baseCtx, occurrence)
	if errors.Is(admitErr, modapi.ErrScheduleNotEligible) {
		if manual || event {
			return settle(admitErr, false)
		}
		return c.settleOwnedSlot(cur, run, admitErr, true)
	}
	if admitErr != nil {
		return settle(admitErr, false)
	}

	if dispatch != nil {
		if err := dispatch.check(baseCtx); err != nil {
			return taskAttemptResult{task: cur, run: run, err: err, handled: true}
		}
	}

	callCtx, cancel := context.WithTimeout(baseCtx, time.Duration(program.TimeoutSeconds)*time.Second+scriptCallGrace)
	defer cancel()
	call := c.host.Call
	if c.host.NodeLayer() {
		call = c.host.NodeCall
	}
	var result proto.ScheduledScriptResult
	if err := call(callCtx, machine, proto.MethodScheduledScript, program, &result); err != nil {
		outErr, unknown := classifyScriptCallError(baseCtx, callCtx, err, c.host.SendUnknown)
		return settle(outErr, unknown)
	}
	if !result.Completed || result.ExitCode == nil {
		return settle(errScriptUnknownOutcome, true)
	}
	if result.Overflow || len(result.Stdout) > proto.ScriptOutputLimit {
		return settle(errScriptOutputOverflow, false)
	}
	if *result.ExitCode != 0 {
		return settle(fmt.Errorf("scheduled script exited with code %d", *result.ExitCode), false)
	}
	payload, err := scriptArtifact(program.Output, result)
	if err != nil {
		return settle(err, false)
	}
	if program.Output == proto.ScriptJSON {
		artifact, ok := consumer.(modapi.ScheduleArtifactConsumer)
		if !ok {
			return settle(errScriptConsumerMissing, false)
		}
		if err := artifact.DispatchArtifact(baseCtx, occurrence, payload); err != nil {
			return settle(err, false)
		}
	}
	return settle(nil, false)
}
