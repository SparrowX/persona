package rolepipeline

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func lifecycleManager(t *testing.T, store *testCASStore, parallel *[]*assistantwire.RolePipeline) *managerHostAdapter {
	t.Helper()
	return &managerHostAdapter{
		OnFn:           func(context.Context) bool { return true },
		LoadReadOnlyFn: func(context.Context, string) (*assistantwire.RolePipeline, error) { return store.load() },
		SaveFn: func(_ context.Context, p *assistantwire.RolePipeline, expected int64, at time.Time) (*assistantwire.RolePipeline, error) {
			return store.save(p, expected, at)
		},
		LogfFn: t.Logf,
		ParallelDispatchFn: func(_ context.Context, _ string, p *assistantwire.RolePipeline) {
			if parallel != nil {
				*parallel = append(*parallel, Clone(p))
			}
		},
	}
}

func parallelSeatDoc(t *testing.T, now time.Time) *assistantwire.RolePipeline {
	t.Helper()
	p := testPipeline(t, 2)
	p.Current, p.State = 1, assistantwire.RolePipelineRunning
	p.Stages[1].ParallelRoles = []assistantwire.CollaborationRoleSlug{"@review", "@codeinsight"}
	reserveParallelStage(p, 1, now)
	for i := range p.Stages[1].VerifySeats {
		seat := &p.Stages[1].VerifySeats[i]
		seat.StartKey, seat.StartReservedAt = proto.NewStartIdempotencyKey(now), now
		seat.MachineID, seat.SessionID = "box", assistantwire.RolePipelineSessionID("seat-"+string(seat.Role))
		seat.State = assistantwire.RolePipelineSeatStateRunning
	}
	return p
}

func TestSyncTaskLifecycleTable(t *testing.T) {
	now := time.Now().UTC().Add(time.Minute)
	cases := []struct {
		name         string
		doc          func() *assistantwire.RolePipeline
		verdict      string
		wantChanged  bool
		wantDispatch bool
		check        func(t *testing.T, got *assistantwire.RolePipeline)
	}{
		{
			name: "start_failed clears pending handoff and reminder",
			doc: func() *assistantwire.RolePipeline {
				p := testPipeline(t, 2)
				p.State = assistantwire.RolePipelineRunning
				p.Delivery = &assistantwire.RoleStageDelivery{Key: "pending"}
				p.ReceiptNudge = &assistantwire.RolePipelineReceiptNudge{StageIndex: 0, Round: 1, Count: 1}
				p.HandedOffToSupervisor, p.Supervisor = true, "supervisor"
				return p
			},
			verdict:     TaskReviewStartFailed,
			wantChanged: true,
			check: func(t *testing.T, got *assistantwire.RolePipeline) {
				if got.State != assistantwire.RolePipelineRunning || got.Delivery != nil || got.ReceiptNudge != nil || got.HandedOffToSupervisor {
					t.Fatalf("start_failed document = %+v", got)
				}
			},
		},
		{
			name: "reopened clears close and dispatches",
			doc: func() *assistantwire.RolePipeline {
				p := testPipeline(t, 2)
				p.State, p.ClosedReason, p.ClosedAt, p.CancelKey = assistantwire.RolePipelineCancelled, assistantwire.RolePipelineClosedTaskCancelled, now, "key"
				return p
			},
			verdict:      TaskReviewReopened,
			wantChanged:  true,
			wantDispatch: true,
			check: func(t *testing.T, got *assistantwire.RolePipeline) {
				if got.State != assistantwire.RolePipelineRunning || got.ClosedReason != "" || !got.CancelReceipts["key"] || len(got.RetiredSeats) != 0 {
					t.Fatalf("reopened document = %+v", got)
				}
			},
		},
		{
			name: "reopened with in-flight delivery waits",
			doc: func() *assistantwire.RolePipeline {
				p := testPipeline(t, 2)
				p.State, p.ClosedReason, p.ClosedAt = assistantwire.RolePipelineCancelled, assistantwire.RolePipelineClosedTaskCancelled, now
				p.Delivery = &assistantwire.RoleStageDelivery{Key: "inflight"}
				return p
			},
			verdict:     TaskReviewReopened,
			wantChanged: true,
			check: func(t *testing.T, got *assistantwire.RolePipeline) {
				if !got.ReopenPending || got.State != assistantwire.RolePipelineCancelled || got.Delivery == nil {
					t.Fatalf("waiting reopen document = %+v", got)
				}
			},
		},
		{
			name: "task_completed closes and retains parallel seats",
			doc: func() *assistantwire.RolePipeline {
				return parallelSeatDoc(t, now)
			},
			verdict:     TaskReviewCompleted,
			wantChanged: true,
			check: func(t *testing.T, got *assistantwire.RolePipeline) {
				if got.State != assistantwire.RolePipelineCancelled || got.ClosedReason != assistantwire.RolePipelineClosedTaskCompleted || len(got.RetiredSeats) != 2 {
					t.Fatalf("task_completed document = state=%s reason=%s retired=%d", got.State, got.ClosedReason, len(got.RetiredSeats))
				}
			},
		},
		{
			name: "task_superseded closes and retains parallel seats",
			doc: func() *assistantwire.RolePipeline {
				return parallelSeatDoc(t, now)
			},
			verdict:     TaskReviewSuperseded,
			wantChanged: true,
			check: func(t *testing.T, got *assistantwire.RolePipeline) {
				if got.State != assistantwire.RolePipelineCancelled || got.ClosedReason != assistantwire.RolePipelineClosedTaskSuperseded || len(got.RetiredSeats) != 2 {
					t.Fatalf("task_superseded document = state=%s reason=%s retired=%d", got.State, got.ClosedReason, len(got.RetiredSeats))
				}
			},
		},
		{
			name: "closed closes and retains parallel seats",
			doc: func() *assistantwire.RolePipeline {
				return parallelSeatDoc(t, now)
			},
			verdict:     TaskReviewClosed,
			wantChanged: true,
			check: func(t *testing.T, got *assistantwire.RolePipeline) {
				if got.State != assistantwire.RolePipelineCancelled || got.ClosedReason != assistantwire.RolePipelineClosedTaskClosed || len(got.RetiredSeats) != 2 {
					t.Fatalf("closed document = state=%s reason=%s retired=%d", got.State, got.ClosedReason, len(got.RetiredSeats))
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := tc.doc()
			store := newTestCASStore(p)
			var wakes []*assistantwire.RolePipeline
			h := lifecycleManager(t, store, &wakes)
			saved, res := SyncTaskLifecycle(t.Context(), h, "t1", tc.verdict, now)
			if saved == nil || res.Changed != tc.wantChanged || res.Dispatch != tc.wantDispatch {
				t.Fatalf("saved=%+v res=%+v, want changed=%v dispatch=%v", saved, res, tc.wantChanged, tc.wantDispatch)
			}
			tc.check(t, saved)
			if tc.wantDispatch && len(wakes) != 0 {
				t.Fatalf("plain reopened stage dispatched through parallel wake: %+v", wakes)
			}
		})
	}
}

func TestSyncTaskLifecycleResetsDispatchOnCASRetry(t *testing.T) {
	now := time.Now().UTC().Add(time.Minute)
	first := testPipeline(t, 2)
	first.State, first.ClosedReason, first.ClosedAt = assistantwire.RolePipelineCancelled, assistantwire.RolePipelineClosedTaskCancelled, now
	second := Clone(first)
	second.Delivery = &assistantwire.RoleStageDelivery{Key: "inflight"}
	second.ReopenPending = true
	var loads, saves int
	h := &managerHostAdapter{
		OnFn: func(context.Context) bool { return true },
		LoadReadOnlyFn: func(context.Context, string) (*assistantwire.RolePipeline, error) {
			loads++
			if loads == 1 {
				return Clone(first), nil
			}
			return Clone(second), nil
		},
		SaveFn: func(_ context.Context, p *assistantwire.RolePipeline, expected int64, at time.Time) (*assistantwire.RolePipeline, error) {
			saves++
			if saves == 1 {
				return nil, ErrConflict
			}
			p.Revision = expected + 1
			return Clone(p), nil
		},
		LogfFn:             t.Logf,
		ParallelDispatchFn: func(context.Context, string, *assistantwire.RolePipeline) {},
	}
	saved, res := SyncTaskLifecycle(t.Context(), h, "t1", TaskReviewReopened, now)
	if saved == nil || loads != 2 || saves != 1 {
		t.Fatalf("loads=%d saves=%d saved=%+v", loads, saves, saved)
	}
	if res.Changed || res.Dispatch {
		t.Fatalf("retry kept a stale dispatch intent: %+v", res)
	}
}

type seatReleaseLedger struct {
	released []assistantwire.RolePipelineVerifySeat
	cleared  bool
	store    *testCASStore
}

func (h *seatReleaseLedger) On(context.Context) bool { return true }
func (h *seatReleaseLedger) Load(context.Context) (*assistantwire.RolePipeline, error) {
	return h.store.load()
}
func (h *seatReleaseLedger) Save(_ context.Context, p *assistantwire.RolePipeline, expected int64, at time.Time) (*assistantwire.RolePipeline, error) {
	h.cleared = len(p.RetiredSeats) == 0
	return h.store.save(p, expected, at)
}
func (h *seatReleaseLedger) Call(context.Context, string, string, any, any) error { return nil }
func (h *seatReleaseLedger) Link(context.Context, assistantwire.RolePipelineStageSession) error {
	return nil
}
func (h *seatReleaseLedger) Release(context.Context, assistantwire.RolePipelineMachineID, assistantwire.RolePipelineSessionID) {
}
func (h *seatReleaseLedger) ReleaseSeat(_ context.Context, seat assistantwire.RolePipelineVerifySeat) error {
	h.released = append(h.released, seat)
	return nil
}

func TestCloseReleasesRetiredSeatsAfterLifecycleSync(t *testing.T) {
	now := time.Now().UTC().Add(time.Minute)
	p := parallelSeatDoc(t, now)
	store := newTestCASStore(p)
	ledger := &seatReleaseLedger{store: store}
	h := lifecycleManager(t, store, nil)
	h.DeliveryFn = func(string) DeliveryHost { return ledger }
	saved, res := SyncTaskLifecycle(t.Context(), h, "t1", TaskReviewCompleted, now)
	if saved == nil || !res.Changed || len(saved.RetiredSeats) != 2 {
		t.Fatalf("close did not retain seats: %+v", saved)
	}
	if err := ReleaseRetiredSeatsFor(t.Context(), h, "t1", saved, now); err != nil {
		t.Fatal(err)
	}
	if len(ledger.released) != 2 || !ledger.cleared {
		t.Fatalf("released=%d cleared=%v", len(ledger.released), ledger.cleared)
	}
	got, _ := store.load()
	if len(got.RetiredSeats) != 0 {
		t.Fatalf("retired seats not cleared: %+v", got.RetiredSeats)
	}
}
