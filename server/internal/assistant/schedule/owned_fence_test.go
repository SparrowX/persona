package schedule

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/modruntime"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/modapi"
)

const fenceSlot = "okr-collection"

type fenceModule struct {
	info     modapi.Info
	consumer modapi.ScheduleConsumer
}

func (m fenceModule) Info() modapi.Info { return m.info }
func (m fenceModule) Register(h modapi.Host) error {
	return h.Schedules().RegisterSlot(fenceSlot, m.consumer)
}

type fenceConsumer struct{}

func (fenceConsumer) DispatchSchedule(context.Context, modapi.ScheduleOccurrence) error { return nil }

type fenceDirections struct {
	dir modapi.WorkspaceDirection
	err error
}

func (d *fenceDirections) Direction(context.Context, modapi.WorkspaceDirectionID) (modapi.WorkspaceDirection, error) {
	return d.dir, d.err
}

type fenceRecords struct {
	calls  int
	before func()
}

func (r *fenceRecords) GetRecords(context.Context, modapi.RecordSpace, modapi.RecordGetQuery) (modapi.RecordGetResult, error) {
	return modapi.RecordGetResult{}, nil
}

func (r *fenceRecords) ScanRecords(context.Context, modapi.RecordSpace, modapi.RecordScanQuery) (modapi.RecordScanResult, error) {
	return modapi.RecordScanResult{}, nil
}

func (r *fenceRecords) CommitRecords(_ context.Context, _ modapi.RecordSpace, _ modapi.RecordCommitRequest) (modapi.RecordCommitResult, error) {
	r.calls++
	if r.before != nil {
		r.before()
	}
	return modapi.RecordCommitResult{}, nil
}

type fenceHarness struct {
	c       *Component
	rt      *modruntime.Runtime
	dirs    *fenceDirections
	records *fenceRecords
	backend modapi.RecordBackend
	task    Task
	key     string
}

func newFenceHarness(t *testing.T) *fenceHarness {
	t.Helper()
	c, _, _ := newBusyScheduleHarness(t, "unused")

	rt := &modruntime.Runtime{}
	info := modapi.Info{
		ID:        "task-workspace",
		API:       modapi.API,
		Origin:    modapi.OriginBuiltin,
		Feature:   "module.task-workspace",
		HotReload: true,
		Schedules: []string{fenceSlot},
	}
	rt.Load([]modapi.Module{fenceModule{info: info, consumer: fenceConsumer{}}}, nil, modapi.Ports{}, nil, nil, t.Logf)

	key := "b/dir/tenure"
	task, err := c.EnsureOwnedTask(t.Context(), "task-workspace", ownedSpec(key))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.SetOwnedTaskEnabled(t.Context(), "task-workspace", key, true); err != nil {
		t.Fatal(err)
	}

	dirs := &fenceDirections{dir: modapi.WorkspaceDirection{
		ID:       modapi.WorkspaceDirectionID("dir-1"),
		TenureID: modapi.WorkspaceTenureID("tenure-1"),
	}}
	records := &fenceRecords{}
	backend := NewOwnedRecordBackend(NewOwnedServices(func() *Component { return c }, rt, dirs), records)

	return &fenceHarness{c: c, rt: rt, dirs: dirs, records: records, backend: backend, task: task, key: key}
}

func (h *fenceHarness) space() modapi.RecordSpace {
	return modapi.RecordSpace{ModuleID: "task-workspace"}
}

func (h *fenceHarness) fence() *modapi.RecordOwnershipFence {
	return &modapi.RecordOwnershipFence{
		OwnerKey:   h.key,
		TaskID:     modapi.OwnedScheduleID(h.task.ID),
		Generation: h.task.Owner.Generation,
		Activation: h.rt.Current().Activation("task-workspace"),
		TenureID:   modapi.WorkspaceTenureID("tenure-1"),
	}
}

func (h *fenceHarness) commitErr(ctx context.Context, fence *modapi.RecordOwnershipFence) error {
	_, err := h.backend.CommitRecords(ctx, h.space(), modapi.RecordCommitRequest{Ownership: fence})
	return err
}

func (h *fenceHarness) commit(t *testing.T, fence *modapi.RecordOwnershipFence) {
	t.Helper()
	if err := h.commitErr(t.Context(), fence); err != nil {
		t.Fatalf("commit: %v", err)
	}
}

func (h *fenceHarness) disableModule(t *testing.T) {
	t.Helper()
	if err := h.rt.Publish(settings.ModuleSwitch{Disabled: []string{"task-workspace"}}, func(bool) {}); err != nil {
		t.Fatal(err)
	}
}

func (h *fenceHarness) enableModule(t *testing.T) {
	t.Helper()
	// task-workspace is default-off and statically opt-in, so re-enabling it
	// must name it in Enabled.
	if err := h.rt.Publish(settings.ModuleSwitch{Enabled: []string{"task-workspace"}}, func(bool) {}); err != nil {
		t.Fatal(err)
	}
}

// fenceLockGate records the lifecycle lock events on one ordered recorder and
// signals when the read lock is entered.
type fenceLockGate struct {
	*modruntime.Runtime
	onEvent  func(string)
	locked   chan struct{}
	onceLock sync.Once
}

func (g *fenceLockGate) CommitReadLock() {
	if g.onEvent != nil {
		g.onEvent("read-lock")
	}
	if g.locked != nil {
		g.onceLock.Do(func() { close(g.locked) })
	}
	g.Runtime.CommitReadLock()
}

func (g *fenceLockGate) CommitReadUnlock() {
	if g.onEvent != nil {
		g.onEvent("read-unlock")
	}
	g.Runtime.CommitReadUnlock()
}

func (h *fenceHarness) useGate(gate *fenceLockGate) {
	h.backend = NewOwnedRecordBackend(NewOwnedServices(func() *Component { return h.c }, gate, h.dirs), h.records)
}

func TestOwnedFenceAdmissionMatrix(t *testing.T) {
	t.Run("valid", func(t *testing.T) {
		h := newFenceHarness(t)
		h.commit(t, h.fence())
		if h.records.calls != 1 {
			t.Fatalf("inner commits = %d, want 1", h.records.calls)
		}
	})

	t.Run("nil fence commits without ownership", func(t *testing.T) {
		h := newFenceHarness(t)
		if _, err := h.backend.CommitRecords(t.Context(), h.space(), modapi.RecordCommitRequest{}); err != nil {
			t.Fatal(err)
		}
		if h.records.calls != 1 {
			t.Fatalf("inner commits = %d, want 1", h.records.calls)
		}
	})

	matrix := []struct {
		name string
		mut  func(*fenceHarness, *modapi.RecordOwnershipFence)
		want error
	}{
		{"activation stale", func(h *fenceHarness, f *modapi.RecordOwnershipFence) { f.Activation = 99 }, modapi.ErrScheduleNotEligible},
		{"task id mismatch", func(h *fenceHarness, f *modapi.RecordOwnershipFence) { f.TaskID = "ot_other" }, modapi.ErrScheduleNotEligible},
		{"generation stale", func(h *fenceHarness, f *modapi.RecordOwnershipFence) { f.Generation = 99 }, modapi.ErrScheduleNotEligible},
		{"tenure stale", func(h *fenceHarness, f *modapi.RecordOwnershipFence) { f.TenureID = "tenure-2" }, modapi.ErrScheduleNotEligible},
		{"task disarmed", func(h *fenceHarness, f *modapi.RecordOwnershipFence) {
			if _, err := h.c.SetOwnedTaskEnabled(t.Context(), "task-workspace", h.key, false); err != nil {
				t.Fatal(err)
			}
		}, modapi.ErrScheduleNotEligible},
		{"direction ended", func(h *fenceHarness, f *modapi.RecordOwnershipFence) { h.dirs.dir.EndedAt = time.Now() }, modapi.ErrScheduleNotEligible},
		{"direction tenure changed", func(h *fenceHarness, f *modapi.RecordOwnershipFence) { h.dirs.dir.TenureID = "tenure-2" }, modapi.ErrScheduleNotEligible},
		{"direction vanished", func(h *fenceHarness, f *modapi.RecordOwnershipFence) { h.dirs.err = errors.New("not found") }, modapi.ErrScheduleNotEligible},
	}
	for _, tc := range matrix {
		t.Run(tc.name, func(t *testing.T) {
			h := newFenceHarness(t)
			f := h.fence()
			tc.mut(h, f)
			err := h.commitErr(t.Context(), f)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if h.records.calls != 0 {
				t.Fatalf("stale fence reached the record engine %d times", h.records.calls)
			}
		})
	}

	t.Run("module unloaded", func(t *testing.T) {
		h := newFenceHarness(t)
		h.disableModule(t)
		err := h.commitErr(t.Context(), h.fence())
		if !errors.Is(err, modapi.ErrScheduleUnavailable) {
			t.Fatalf("err = %v, want ErrScheduleUnavailable", err)
		}
		if h.records.calls != 0 {
			t.Fatalf("unloaded module committed %d batches", h.records.calls)
		}
	})

	t.Run("reloaded activation epoch", func(t *testing.T) {
		h := newFenceHarness(t)
		h.disableModule(t)
		h.enableModule(t)
		if got := h.rt.Current().Activation("task-workspace"); got != 2 {
			t.Fatalf("activation = %d, want 2", got)
		}
		// The old epoch token is stale even though the same key/task survives.
		old := h.fence()
		old.Activation = 1
		if err := h.commitErr(t.Context(), old); !errors.Is(err, modapi.ErrScheduleNotEligible) {
			t.Fatalf("old epoch err = %v, want ErrScheduleNotEligible", err)
		}
		// The new epoch admits the exact same binding.
		h.commit(t, h.fence())
	})
}

// TestOwnedFenceCommitSpansRecordCommit proves the read lock is held across the
// whole inner commit: the engine call finishes before the read unlock, and a
// boundary write lock can only be acquired after that unlock. Every event is
// ordered through one mutex-protected recorder and synchronized by channels,
// so the check is deterministic without wall-clock sleeps.
func TestOwnedFenceCommitSpansRecordCommit(t *testing.T) {
	h := newFenceHarness(t)

	var mu sync.Mutex
	var events []string
	mark := func(name string) {
		mu.Lock()
		events = append(events, name)
		mu.Unlock()
	}
	gate := &fenceLockGate{Runtime: h.rt, onEvent: mark}
	h.useGate(gate)

	entered := make(chan struct{})
	release := make(chan struct{})
	h.records.before = func() {
		mark("inner-start")
		close(entered)
		<-release
		mark("inner-end")
	}

	done := make(chan error, 1)
	go func() { done <- h.commitErr(context.Background(), h.fence()) }()
	<-entered

	writeAcquired := make(chan struct{})
	go func() {
		h.rt.CommitWriteLock()
		mark("write-lock")
		close(writeAcquired)
		h.rt.CommitWriteUnlock()
	}()

	close(release)
	if err := <-done; err != nil {
		t.Fatalf("fenced commit: %v", err)
	}
	<-writeAcquired

	mu.Lock()
	got := append([]string(nil), events...)
	mu.Unlock()
	want := []string{"read-lock", "inner-start", "inner-end", "read-unlock", "write-lock"}
	if len(got) != len(want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("events = %v, want %v", got, want)
		}
	}
}

// TestOwnedFenceTenureEndBlocksCommit verifies a commit that arrives while the
// tenure-end boundary holds the write lock waits for the boundary, then reads
// the ended projection and is rejected; it never reaches the record engine.
func TestOwnedFenceTenureEndBlocksCommit(t *testing.T) {
	h := newFenceHarness(t)
	locked := make(chan struct{})
	gate := &fenceLockGate{Runtime: h.rt, locked: locked}
	h.useGate(gate)

	h.rt.CommitWriteLock()
	h.dirs.dir.EndedAt = time.Unix(10, 0)

	done := make(chan error, 1)
	go func() { done <- h.commitErr(context.Background(), h.fence()) }()
	<-locked // the commit has entered the read lock while the boundary holds the write lock

	h.rt.CommitWriteUnlock()
	err := <-done
	if !errors.Is(err, modapi.ErrScheduleNotEligible) {
		t.Fatalf("post-end commit err = %v, want ErrScheduleNotEligible", err)
	}
	if h.records.calls != 0 {
		t.Fatalf("commit reached the engine after tenure end: %d", h.records.calls)
	}
}

// TestRetireRemovedOwnedModules retires every task of a module removed by the
// hot switch after its jobs join.
func TestRetireRemovedOwnedModules(t *testing.T) {
	h := newFenceHarness(t)
	before := h.rt.Current()
	h.disableModule(t)
	after := h.rt.Current()
	removed := modruntime.RemovedModules(before, after)

	RetireRemovedOwnedModules(t.Context(), func() *Component { return h.c }, t.Logf)(removed)

	got, ok, err := h.c.OwnedTask(t.Context(), "task-workspace", h.key)
	if err != nil || !ok {
		t.Fatalf("owned task lookup: ok=%v err=%v", ok, err)
	}
	if got.Enabled {
		t.Fatal("removed module's task was not retired")
	}

	if len(removed) != 1 || removed[0] != "task-workspace" {
		t.Fatalf("removed modules = %v", removed)
	}
	if again := modruntime.RemovedModules(after, after); len(again) != 0 {
		t.Fatalf("same-generation diff = %v", again)
	}

	// Retiring again is an idempotent no-op.
	RetireRemovedOwnedModules(t.Context(), func() *Component { return h.c }, t.Logf)(removed)
}
