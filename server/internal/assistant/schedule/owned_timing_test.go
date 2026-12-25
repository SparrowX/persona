package schedule

import (
	"testing"
)

func TestOwnedInspectionReportsOnlyLiveTiming(t *testing.T) {
	h := newFenceHarness(t)
	backend := NewOwnedScheduleBackend(NewOwnedServices(func() *Component { return h.c }, h.rt, h.dirs))
	ctx := t.Context()
	const module = "task-workspace"
	task, ok, err := h.c.OwnedTask(ctx, module, h.key)
	if err != nil || !ok {
		t.Fatal("missing owned task", err)
	}
	snap, err := backend.InspectOwnedTask(ctx, module, h.key)
	if err != nil || snap.NextRunAt.IsZero() || !snap.NextRunAt.Equal(task.At) || !snap.LastAttemptAt.IsZero() {
		t.Fatalf("new task: %+v %v", snap, err)
	}
	if _, err := h.c.SetOwnedTaskEnabled(ctx, module, h.key, false); err != nil {
		t.Fatal(err)
	}
	off, err := backend.InspectOwnedTask(ctx, module, h.key)
	if err != nil || off.Enabled || !off.NextRunAt.IsZero() {
		t.Fatalf("disabled timing: %+v %v", off, err)
	}
	if _, err := backend.InspectOwnedTask(ctx, "unrelated", h.key); err == nil {
		t.Fatal("another module read the task")
	}
}
