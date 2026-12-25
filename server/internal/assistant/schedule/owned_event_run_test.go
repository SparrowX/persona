package schedule

import (
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
)

const testMergeEventName = "workspace.delivery.merged"

func armEventCollector(t *testing.T, c *Component, consumer modapi.ScheduleConsumer, key, dir string, allowManual bool) time.Time {
	t.Helper()
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	c.sched.now = func() time.Time { return now }
	armOwnedCollector(t, c, consumer, key)
	spec := ownedCollectorSpec(dir, `printf '{"version":1,"payload":{"measured":7}}'`, allowManual)
	spec.EventSource = testMergeEventName
	if _, err := c.AuthorizeOwnedScript(t.Context(), "task-workspace", key, spec); err != nil {
		t.Fatalf("authorize event collector: %v", err)
	}
	return now
}

func TestRunOwnedEventUsesIndependentGrantAndKeepsCursor(t *testing.T) {
	ctx := t.Context()
	c, h, dir := newScriptScheduleHarness(t, "node-1")
	key := "b/dir/term"
	consumer := &ownedArtifactConsumer{}
	now := armEventCollector(t, c, consumer, key, dir, false)

	before, _, err := c.OwnedTask(ctx, "task-workspace", key)
	if err != nil {
		t.Fatal(err)
	}
	cursorBefore := before.At

	eventKey := "merge-abcdef0123456789"
	out, err := c.RunOwnedEvent(ctx, "task-workspace", key, eventKey, testMergeEventName, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("RunOwnedEvent: %v", err)
	}
	if out.Unknown || string(out.RunID) != ownedRunID("task-workspace", key, eventKey) {
		t.Fatalf("event run = %+v", out)
	}
	if h.rpcCalls.Load() != 1 {
		t.Fatalf("node RPC calls = %d", h.rpcCalls.Load())
	}
	if len(consumer.scheduleOcc) != 1 || len(consumer.artifactOcc) != 1 {
		t.Fatalf("consumer calls schedule=%d artifact=%d", len(consumer.scheduleOcc), len(consumer.artifactOcc))
	}
	occ := consumer.scheduleOcc[0]
	if occ.EventKey != eventKey || occ.RequestID != "" || occ.RunID != out.RunID || occ.OwnerKey != key {
		t.Fatalf("event occurrence = %+v", occ)
	}
	if string(consumer.payloads[0]) != `{"measured":7}` {
		t.Fatalf("artifact payload = %s", consumer.payloads[0])
	}
	after, _, err := c.OwnedTask(ctx, "task-workspace", key)
	if err != nil {
		t.Fatal(err)
	}
	if !after.At.Equal(cursorBefore) {
		t.Fatalf("event run advanced scheduled cursor: before=%v after=%v", cursorBefore, after.At)
	}
}

func TestRunOwnedEventRejectsWrongGrantAndOldMerge(t *testing.T) {
	ctx := t.Context()
	c, h, dir := newScriptScheduleHarness(t, "node-1")
	key := "b/dir/term"
	consumer := &ownedArtifactConsumer{}
	now := armEventCollector(t, c, consumer, key, dir, true)

	for _, tc := range []struct {
		name      string
		eventName string
		mergedAt  time.Time
	}{
		{name: "wrong event source", eventName: "other.delivery", mergedAt: now.Add(time.Minute)},
		{name: "before enabled period", eventName: testMergeEventName, mergedAt: now.Add(-time.Minute)},
		{name: "zero merge time", eventName: testMergeEventName, mergedAt: time.Time{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := h.rpcCalls.Load()
			_, err := c.RunOwnedEvent(ctx, "task-workspace", key, "merge-key-"+tc.name, tc.eventName, tc.mergedAt)
			if !errors.Is(err, errScriptApprovalRequired) {
				t.Fatalf("err = %v, want approval required", err)
			}
			if h.rpcCalls.Load() != before || len(consumer.scheduleOcc) != 0 {
				t.Fatal("rejected event reached admission or node")
			}
		})
	}
}

func TestRunOwnedEventRequiresEventGrantEvenWhenManualAllowed(t *testing.T) {
	ctx := t.Context()
	c, h, dir := newScriptScheduleHarness(t, "node-1")
	key := "b/dir/term"
	consumer := &ownedArtifactConsumer{}
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	c.sched.now = func() time.Time { return now }
	armOwnedCollector(t, c, consumer, key)
	spec := ownedCollectorSpec(dir, `printf '{"version":1,"payload":{}}'`, true)
	if _, err := c.AuthorizeOwnedScript(ctx, "task-workspace", key, spec); err != nil {
		t.Fatal(err)
	}

	_, err := c.RunOwnedEvent(ctx, "task-workspace", key, "merge-key", testMergeEventName, now)
	if !errors.Is(err, errScriptApprovalRequired) {
		t.Fatalf("manual grant authorized event: %v", err)
	}
	if h.rpcCalls.Load() != 0 || len(consumer.scheduleOcc) != 0 {
		t.Fatal("event execution started under manual-only grant")
	}
}

func TestRunOwnedEventConsumerIneligibleSurfacesForTerminalization(t *testing.T) {
	ctx := t.Context()
	c, h, dir := newScriptScheduleHarness(t, "node-1")
	key := "b/dir/term"
	consumer := &ownedArtifactConsumer{scheduleErr: modapi.ErrScheduleNotEligible}
	now := armEventCollector(t, c, consumer, key, dir, false)

	_, err := c.RunOwnedEvent(ctx, "task-workspace", key, "merge-key", testMergeEventName, now)
	if !errors.Is(err, modapi.ErrScheduleNotEligible) {
		t.Fatalf("err = %v, want not eligible", err)
	}
	if h.rpcCalls.Load() != 0 {
		t.Fatal("ineligible admission reached the node")
	}
}
