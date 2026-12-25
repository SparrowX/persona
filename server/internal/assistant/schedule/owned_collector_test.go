package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type ownedArtifactConsumer struct {
	scheduleOcc []modapi.ScheduleOccurrence
	artifactOcc []modapi.ScheduleOccurrence
	payloads    []json.RawMessage
	scheduleErr error
	artifactErr error
}

func (c *ownedArtifactConsumer) DispatchSchedule(_ context.Context, occ modapi.ScheduleOccurrence) error {
	c.scheduleOcc = append(c.scheduleOcc, occ)
	return c.scheduleErr
}

func (c *ownedArtifactConsumer) DispatchArtifact(_ context.Context, occ modapi.ScheduleOccurrence, payload json.RawMessage) error {
	c.artifactOcc = append(c.artifactOcc, occ)
	c.payloads = append(c.payloads, append(json.RawMessage(nil), payload...))
	return c.artifactErr
}

func ownedCollectorSpec(dir, source string, allowManual bool) modapi.CollectorSpec {
	return modapi.CollectorSpec{
		Directory:   dir,
		AllowManual: allowManual,
		Program: proto.ScheduledScript{
			Interpreter:    "/bin/sh",
			Source:         source,
			Directory:      dir,
			TimeoutSeconds: 10,
			Output:         proto.ScriptJSON,
		},
	}
}

func armOwnedCollector(t *testing.T, c *Component, consumer modapi.ScheduleConsumer, key string) {
	t.Helper()
	if _, err := c.EnsureOwnedTask(t.Context(), "task-workspace", ownedSpec(key)); err != nil {
		t.Fatal(err)
	}
	c.SetOwnedSlotResolver(func(Task) (modapi.ScheduleConsumer, error) { return consumer, nil })
	if _, err := c.SetOwnedTaskEnabled(t.Context(), "task-workspace", key, true); err != nil {
		t.Fatal(err)
	}
}

func TestAuthorizeOwnedCollectorPinsExecutorAndRunsArtifact(t *testing.T) {
	ctx := t.Context()
	c, h, dir := newScriptScheduleHarness(t, "node-1")
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	c.sched.now = func() time.Time { return now }
	key := "b/dir/term"
	consumer := &ownedArtifactConsumer{}
	armOwnedCollector(t, c, consumer, key)

	spec := ownedCollectorSpec(dir, `printf '{"version":1,"payload":{"measured":7}}'`, true)
	saved, err := c.AuthorizeOwnedScript(ctx, "task-workspace", key, spec)
	if err != nil {
		t.Fatalf("AuthorizeOwnedScript: %v", err)
	}
	if saved.ExecutionMachineID != "node-1" || saved.Script.Program.MachineID != "node-1" {
		t.Fatalf("executor not pinned to configured node: %+v", saved.Script.Program)
	}
	if saved.Script.Owner != key || saved.Script.Consumer != "task-workspace/okr-collection" ||
		saved.Script.AllowManual != true {
		t.Fatalf("scope identity = %+v", saved.Script)
	}
	grant := c.collectorGrant(saved)
	if !grant.Approved || !grant.AllowManual || grant.Consumer != "task-workspace/okr-collection" ||
		grant.MachineID != "node-1" || grant.Generation != saved.Owner.Generation {
		t.Fatalf("collector grant projection = %+v", grant)
	}
	if len(h.asked) != 1 || h.asked[0].ToolName != proto.ScheduledScriptApprovalTool {
		t.Fatalf("owner card = %+v", h.asked)
	}

	before, ok, err := c.OwnedTask(ctx, "task-workspace", key)
	if err != nil || !ok {
		t.Fatalf("owned task: %+v %v", before, err)
	}
	cursorBefore := before.At

	out, err := c.RunOwnedManual(ctx, "task-workspace", key, "request-1")
	if err != nil {
		t.Fatalf("RunOwnedManual: %v", err)
	}
	if out.Unknown || out.RunID != modapi.ScheduleRunID(ownedRunID("task-workspace", key, "request-1")) {
		t.Fatalf("manual run = %+v", out)
	}
	if h.rpcCalls.Load() != 1 {
		t.Fatalf("node RPC calls = %d", h.rpcCalls.Load())
	}
	if len(consumer.scheduleOcc) != 1 || len(consumer.artifactOcc) != 1 {
		t.Fatalf("consumer calls schedule=%d artifact=%d", len(consumer.scheduleOcc), len(consumer.artifactOcc))
	}
	occ := consumer.scheduleOcc[0]
	if occ.RequestID != "request-1" || string(occ.RunID) != string(out.RunID) || occ.OwnerKey != key {
		t.Fatalf("occurrence = %+v", occ)
	}
	if string(consumer.payloads[0]) != `{"measured":7}` {
		t.Fatalf("artifact payload = %s", consumer.payloads[0])
	}
	after, _, err := c.OwnedTask(ctx, "task-workspace", key)
	if err != nil {
		t.Fatal(err)
	}
	if !after.At.Equal(cursorBefore) {
		t.Fatalf("manual run advanced scheduled cursor: before=%v after=%v", cursorBefore, after.At)
	}
}

func TestAuthorizeOwnedCollectorRejectsForeignDestination(t *testing.T) {
	ctx := t.Context()
	c, h, dir := newScriptScheduleHarness(t, "node-1")
	key := "b/dir/term"
	consumer := &ownedArtifactConsumer{}
	armOwnedCollector(t, c, consumer, key)

	spec := ownedCollectorSpec(dir, "true", true)
	spec.MachineID = "node-other"
	if _, err := c.AuthorizeOwnedScript(ctx, "task-workspace", key, spec); !errors.Is(err, errScriptNodeUnsupported) {
		t.Fatalf("foreign destination: %v", err)
	}
	if h.rpcCalls.Load() != 0 {
		t.Fatal("rejected authorization reached node")
	}
}

func TestRunOwnedManualDeniedWhenNotManualApproved(t *testing.T) {
	ctx := t.Context()
	c, h, dir := newScriptScheduleHarness(t, "node-1")
	key := "b/dir/term"
	consumer := &ownedArtifactConsumer{}
	armOwnedCollector(t, c, consumer, key)
	if _, err := c.AuthorizeOwnedScript(ctx, "task-workspace", key,
		ownedCollectorSpec(dir, "true", false)); err != nil {
		t.Fatal(err)
	}

	if _, err := c.RunOwnedManual(ctx, "task-workspace", key, "r-1"); !errors.Is(err, errScriptManualDenied) {
		t.Fatalf("manual denied: %v", err)
	}
	if h.rpcCalls.Load() != 0 || len(consumer.scheduleOcc) != 0 {
		t.Fatalf("denied run executed: rpc=%d schedule=%d", h.rpcCalls.Load(), len(consumer.scheduleOcc))
	}
}

func TestRunOwnedManualRevokedDigestStopsBeforeNode(t *testing.T) {
	ctx := t.Context()
	c, h, dir := newScriptScheduleHarness(t, "node-1")
	key := "b/dir/term"
	consumer := &ownedArtifactConsumer{}
	armOwnedCollector(t, c, consumer, key)
	saved, err := c.AuthorizeOwnedScript(ctx, "task-workspace", key,
		ownedCollectorSpec(dir, `printf '{"version":1,"payload":{}}'`, true))
	if err != nil {
		t.Fatal(err)
	}

	c.sched.Mu.Lock()
	for i := range c.sched.Tasks {
		if c.sched.Tasks[i].ID == saved.ID {
			c.sched.Tasks[i].Script.Approval.Digest = "0000000000000000000000000000000000000000000000000000000000000000"
		}
	}
	c.sched.Mu.Unlock()

	if _, err := c.RunOwnedManual(ctx, "task-workspace", key, "r-1"); err == nil {
		t.Fatal("tampered digest executed")
	}
	if h.rpcCalls.Load() != 0 || len(consumer.scheduleOcc) != 0 {
		t.Fatal("revoked grant reached admission or node")
	}
}

func TestRunOwnedManualUnknownOutcomeIsReported(t *testing.T) {
	ctx := t.Context()
	c, h, dir := newScriptScheduleHarness(t, "node-1")
	h.nodeFn = func(context.Context, string, string, json.RawMessage) (any, error) {
		return nil, rpc.ErrClosed
	}
	key := "b/dir/term"
	consumer := &ownedArtifactConsumer{}
	armOwnedCollector(t, c, consumer, key)
	if _, err := c.AuthorizeOwnedScript(ctx, "task-workspace", key,
		ownedCollectorSpec(dir, `printf '{"version":1,"payload":{}}'`, true)); err != nil {
		t.Fatal(err)
	}

	out, err := c.RunOwnedManual(ctx, "task-workspace", key, "r-unknown")
	if err == nil {
		t.Fatal("unknown node outcome must return an error")
	}
	if !out.Unknown {
		t.Fatalf("run = %+v, want unknown", out)
	}
	if len(consumer.artifactOcc) != 0 {
		t.Fatal("artifact dispatched after unknown node outcome")
	}
}

func TestScheduledOwnedScriptSkipsWhenConsumerIneligible(t *testing.T) {
	ctx := t.Context()
	c, h, dir := newScriptScheduleHarness(t, "node-1")
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	c.sched.now = func() time.Time { return now }
	key := "b/dir/term"
	consumer := &ownedArtifactConsumer{scheduleErr: modapi.ErrScheduleNotEligible}
	armOwnedCollector(t, c, consumer, key)
	task, err := c.EnsureOwnedTask(ctx, "task-workspace", ownedSpec(key))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.AuthorizeOwnedScript(ctx, "task-workspace", key,
		ownedCollectorSpec(dir, `printf '{"version":1,"payload":{}}'`, true)); err != nil {
		t.Fatal(err)
	}

	result := c.runOwnedSlotOnce(task, now, now, false, false, nil)
	if result.err != nil || result.run.Status != RunSkipped {
		t.Fatalf("scheduled ineligible = err=%v status=%q", result.err, result.run.Status)
	}
	if h.rpcCalls.Load() != 0 {
		t.Fatal("ineligible scheduled occurrence reached node")
	}
	occ := consumer.scheduleOcc[0]
	if occ.RequestID != "" {
		t.Fatalf("scheduled occurrence carried manual identity: %+v", occ)
	}
}

// TestReapprovalSeedsEventsFromForEnabledUpgradeTask reproduces an enabled
// binding persisted before the event trigger existed: its Owner.EventsFrom is
// zero and enabling never runs again because the enabled state is unchanged.
// Reapproving with the event source must seed the boundary at the decision
// instant, admit later merges and keep older merges excluded.
func TestReapprovalSeedsEventsFromForEnabledUpgradeTask(t *testing.T) {
	ctx := t.Context()
	c, h, dir := newScriptScheduleHarness(t, "node-1")
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	c.sched.now = func() time.Time { return now }
	key := "b/dir/term"
	consumer := &ownedArtifactConsumer{}
	armOwnedCollector(t, c, consumer, key)

	// Pre-upgrade approval carried no event source.
	if _, err := c.AuthorizeOwnedScript(ctx, "task-workspace", key,
		ownedCollectorSpec(dir, `printf '{"version":1,"payload":{}}'`, true)); err != nil {
		t.Fatalf("legacy approval: %v", err)
	}
	// The upgrade row has no enabled-period boundary.
	c.sched.Mu.Lock()
	for i := range c.sched.Tasks {
		if c.sched.Tasks[i].Owner != nil && c.sched.Tasks[i].Owner.Key == key {
			c.sched.Tasks[i].Owner.EventsFrom = time.Time{}
		}
	}
	c.sched.Mu.Unlock()

	eventSpec := ownedCollectorSpec(dir, `printf '{"version":1,"payload":{"measured":7}}'`, false)
	eventSpec.EventSource = testMergeEventName
	saved, err := c.AuthorizeOwnedScript(ctx, "task-workspace", key, eventSpec)
	if err != nil {
		t.Fatalf("event reapproval: %v", err)
	}
	if saved.Owner == nil || saved.Owner.EventsFrom.IsZero() {
		t.Fatalf("EventsFrom not seeded: %+v", saved.Owner)
	}
	if !saved.Owner.EventsFrom.Equal(now) {
		t.Fatalf("EventsFrom = %v, want approval instant %v", saved.Owner.EventsFrom, now)
	}

	stored, ok, err := c.OwnedTask(ctx, "task-workspace", key)
	if err != nil || !ok {
		t.Fatalf("reload owned task: %+v %v", stored, err)
	}
	if !stored.Owner.EventsFrom.Equal(now) {
		t.Fatalf("persisted EventsFrom = %v", stored.Owner.EventsFrom)
	}

	// A merge before the authorization window stays rejected without node RPC.
	before := h.rpcCalls.Load()
	if _, err := c.RunOwnedEvent(ctx, "task-workspace", key, "merge-old",
		testMergeEventName, now.Add(-time.Minute)); !errors.Is(err, errScriptApprovalRequired) {
		t.Fatalf("old merge err = %v, want approval required", err)
	}
	if h.rpcCalls.Load() != before {
		t.Fatal("old merge reached the node")
	}

	// The same-instant merge is inside the new window and runs once.
	out, err := c.RunOwnedEvent(ctx, "task-workspace", key, "merge-new",
		testMergeEventName, now)
	if err != nil {
		t.Fatalf("merge after reapproval: %v", err)
	}
	if out.Unknown || h.rpcCalls.Load() != before+1 {
		t.Fatalf("event run = %+v rpc=%d", out, h.rpcCalls.Load())
	}
}

// TestReapprovalPreservesExistingEventsFrom keeps the current enabled period
// boundary when it is already known; the seed only repairs legacy zero rows.
func TestReapprovalPreservesExistingEventsFrom(t *testing.T) {
	ctx := t.Context()
	c, _, dir := newScriptScheduleHarness(t, "node-1")
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	c.sched.now = func() time.Time { return now }
	key := "b/dir/term"
	consumer := &ownedArtifactConsumer{}
	armEventCollector(t, c, consumer, key, dir, false)

	later := now.Add(time.Hour)
	c.sched.now = func() time.Time { return later }
	spec := ownedCollectorSpec(dir, `printf '{"version":1,"payload":{"measured":7}}'`, false)
	spec.EventSource = testMergeEventName
	saved, err := c.AuthorizeOwnedScript(ctx, "task-workspace", key, spec)
	if err != nil {
		t.Fatalf("reapproval: %v", err)
	}
	if !saved.Owner.EventsFrom.Equal(now) {
		t.Fatalf("EventsFrom = %v, want preserved enable boundary %v", saved.Owner.EventsFrom, now)
	}
}

// TestReapprovalDoesNotSeedBoundaryWhileDisabled leaves the boundary to
// SetOwnedTaskEnabled when the task is later armed.
func TestReapprovalDoesNotSeedBoundaryWhileDisabled(t *testing.T) {
	ctx := t.Context()
	c, _, dir := newScriptScheduleHarness(t, "node-1")
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	c.sched.now = func() time.Time { return now }
	key := "b/dir/term"
	consumer := &ownedArtifactConsumer{}
	armOwnedCollector(t, c, consumer, key)
	if _, err := c.SetOwnedTaskEnabled(ctx, "task-workspace", key, false); err != nil {
		t.Fatal(err)
	}
	c.sched.Mu.Lock()
	for i := range c.sched.Tasks {
		if c.sched.Tasks[i].Owner != nil && c.sched.Tasks[i].Owner.Key == key {
			c.sched.Tasks[i].Owner.EventsFrom = time.Time{}
		}
	}
	c.sched.Mu.Unlock()

	spec := ownedCollectorSpec(dir, `printf '{"version":1,"payload":{}}'`, false)
	spec.EventSource = testMergeEventName
	saved, err := c.AuthorizeOwnedScript(ctx, "task-workspace", key, spec)
	if err != nil {
		t.Fatalf("reapproval while disabled: %v", err)
	}
	if !saved.Owner.EventsFrom.IsZero() {
		t.Fatalf("disabled task got EventsFrom = %v", saved.Owner.EventsFrom)
	}
	enabled, err := c.SetOwnedTaskEnabled(ctx, "task-workspace", key, true)
	if err != nil {
		t.Fatal(err)
	}
	if enabled.Owner.EventsFrom.IsZero() || !enabled.Owner.EventsFrom.Equal(now) {
		t.Fatalf("enable boundary = %+v", enabled.Owner)
	}
}
