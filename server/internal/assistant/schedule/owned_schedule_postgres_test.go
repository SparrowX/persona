package schedule

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
)

// TestPostgresOwnedTaskLifecycle exercises the exact reverse reference and
// generic-API guards against the real settings CAS store.
func TestPostgresOwnedTaskLifecycle(t *testing.T) {
	ctx := t.Context()
	store, _ := kernelFixture(t)
	component, _ := kernelManager(t, store, Task{ID: "seed", Prompt: "x", Repeat: RepeatInterval, EveryMinutes: 15, Enabled: true})

	spec := ownedSpec("pg/b/k")
	created, err := component.EnsureOwnedTask(ctx, "task-workspace", spec)
	if err != nil {
		t.Fatal(err)
	}
	if created.Enabled {
		t.Fatal("created enabled")
	}
	if _, err := component.SetOwnedTaskEnabled(ctx, "task-workspace", spec.Key, true); err != nil {
		t.Fatal(err)
	}
	if deleted, err := component.DeleteTask(ctx, created.ID); err != nil || deleted {
		t.Fatalf("delete owned: deleted=%v err=%v", deleted, err)
	}
	if _, err := component.RunTaskNow(ctx, created.ID, time.Now()); !errors.Is(err, errTaskNotFound) {
		t.Fatalf("run owned: %v", err)
	}
	if _, err := component.ChangeNextSkip(ctx, created.ID, time.Now(), "tok", false); !errors.Is(err, errSkipNextGone) {
		t.Fatalf("skip owned: %v", err)
	}
	if err := component.RetireOwnedTask(ctx, "task-workspace", spec.Key, modapi.OwnedScheduleID(created.ID)); err != nil {
		t.Fatal(err)
	}

	var stored []Task
	if _, err := store.Setting(ctx, TasksKey, &stored); err != nil {
		t.Fatal(err)
	}
	var found *Task
	for i := range stored {
		if stored[i].Owner != nil && stored[i].Owner.Key == spec.Key {
			found = &stored[i]
		}
	}
	if found == nil || found.Enabled {
		t.Fatalf("persisted owned task missing or enabled: %+v", found)
	}
}

// TestPostgresConcurrentOwnedEnsure drives separate Component instances (as
// two managers sharing the database) through the same ensure barrier. The
// reverse reference must remain one task for the module/key.
func TestPostgresConcurrentOwnedEnsure(t *testing.T) {
	ctx := t.Context()
	store, _ := kernelFixture(t)
	const components = 4
	const perComponent = 4
	comps := make([]*Component, components)
	for i := range comps {
		comps[i], _ = kernelManager(t, store, Task{ID: "seed", Prompt: "x", Repeat: RepeatInterval, EveryMinutes: 15, Enabled: true})
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, components*perComponent)
	for i := 0; i < components; i++ {
		for range perComponent {
			wg.Add(1)
			go func(c *Component) {
				defer wg.Done()
				<-start
				_, err := c.EnsureOwnedTask(ctx, "task-workspace", ownedSpec("pg/concurrent"))
				if err != nil {
					errs <- err
				}
			}(comps[i])
		}
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		// CAS exhaustion under contention is recoverable by reconciliation; it
		// must never surface a corrupt or duplicated reference.
		t.Logf("ensure error under contention (retryable): %v", err)
	}

	var stored []Task
	if _, err := store.Setting(ctx, TasksKey, &stored); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i := range stored {
		if stored[i].Owner != nil && stored[i].Owner.Key == "pg/concurrent" {
			ids = append(ids, stored[i].ID)
		}
	}
	if len(ids) != 1 {
		t.Fatalf("want exactly one reverse-bound task, got %d: %v", len(ids), ids)
	}
}
