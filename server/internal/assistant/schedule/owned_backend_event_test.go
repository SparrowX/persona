package schedule

import (
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
)

type fakeOwnedLifecycle struct {
	loaded     bool
	activation uint64
	consumers  map[string]modapi.ScheduleConsumer
	readLocks  int
	writeLocks int
}

func (f *fakeOwnedLifecycle) CommitReadLock()   { f.readLocks++ }
func (f *fakeOwnedLifecycle) CommitReadUnlock() {}
func (f *fakeOwnedLifecycle) OwnedActivation(string) uint64 {
	return f.activation
}
func (f *fakeOwnedLifecycle) OwnedModuleLoaded(string) bool { return f.loaded }
func (f *fakeOwnedLifecycle) OwnedScheduleConsumer(moduleID, slot string) (modapi.ScheduleConsumer, bool) {
	consumer, ok := f.consumers[moduleID+"/"+slot]
	return consumer, ok
}

// A disabled, unloaded or activation-less module must be rejected before the
// durable schedule component is touched: zero event callbacks and zero writes.
func TestOwnedEventBackendFailClosedWithoutLiveGeneration(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct {
		name       string
		loaded     bool
		activation uint64
	}{
		{name: "unloaded", loaded: false, activation: 1},
		{name: "no activation epoch", loaded: true, activation: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runtime := &fakeOwnedLifecycle{loaded: tc.loaded, activation: tc.activation}
			scheduleCalled := false
			services := NewOwnedServices(
				func() *Component {
					scheduleCalled = true
					return nil
				},
				runtime, nil,
			)
			backend := NewOwnedScheduleBackend(services)

			_, err := backend.RunOwnedEvent(ctx, "task-workspace", "b/dir/term",
				"merge-abcdef0123456789", "workspace.delivery.merged",
				time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC))
			if !errors.Is(err, modapi.ErrScheduleUnavailable) {
				t.Fatalf("err = %v, want ErrScheduleUnavailable", err)
			}
			if scheduleCalled {
				t.Fatal("schedule component reached for a non-live module generation")
			}
		})
	}
}
