package rolepipeline

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestRecoverExecutesSideEffectOnceForConcurrentSameKey(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	base := stoppedStagePipeline(t, now)
	base.State = assistantwire.RolePipelineNeedsUser
	h := &recoveryFixture{testCASStore: newTestCASStore(base), lang: "en", facts: TaskFacts{Lang: "en"}}
	h.rev, h.doc.Revision = 1, 1
	var calls atomic.Int32
	release := make(chan struct{})
	h.setSideEffect(func(assistantwire.RolePipelineRecoveryAction) error {
		calls.Add(1)
		<-release
		return nil
	})
	const n = 10
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Go(func() {
			_, _, errs[i] = Recover(ctx, h, "t1", assistantwire.RolePipelineRecoverRequest{
				Action: assistantwire.RolePipelineRecoveryActionRetryStage, ExpectedRevision: 1, IdempotencyKey: "same-key",
			}, now)
		})
	}
	close(release)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("call %d err = %v", i, err)
		}
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("side effect executed %d times, want exactly 1", got)
	}
	redispatch, _, _, _, _ := h.counts()
	if redispatch != 1 {
		t.Fatalf("redispatch calls = %d, want 1", redispatch)
	}
	final, _ := h.load()
	if len(final.RecoveryOps) != 1 || final.RecoveryOps[0].Pending || final.RecoveryOps[0].CompletedAt.IsZero() || final.RecoveryOps[0].EffectKey == "" {
		t.Fatalf("final recovery op = %+v", final.RecoveryOps)
	}
	h.mu.Lock()
	keys := append([]string(nil), h.redispatchKeys...)
	h.mu.Unlock()
	if len(keys) != 1 || keys[0] != final.RecoveryOps[0].EffectKey {
		t.Fatalf("redispatch keys = %v, want stable %q", keys, final.RecoveryOps[0].EffectKey)
	}
}

func TestParallelRecoveryIsolatesGenerationAndReleasesOldSeats(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	p := parallelPipeline(t, 2, "@qa", "@sec")
	p.Current, p.State = 1, assistantwire.RolePipelineNeedsUser
	oldGen := p.Stages[1].VerifyGeneration
	for i := range p.Stages[1].VerifySeats {
		seat := &p.Stages[1].VerifySeats[i]
		seat.State = assistantwire.RolePipelineSeatStateFailed
		seat.MachineID, seat.SessionID = "box", assistantwire.RolePipelineSessionID("old-"+strings.TrimPrefix(string(seat.Role), "@"))
		seat.StartedAt = now
	}
	oldDoc := Clone(p)
	h := &recoveryFixture{testCASStore: newTestCASStore(p), lang: "en", facts: TaskFacts{Lang: "en"}}
	h.setSideEffect(func(assistantwire.RolePipelineRecoveryAction) error { return errors.New("offline") })
	if _, _, err := Recover(ctx, h, "t1", assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionRetryStage, IdempotencyKey: "par-retry"}, now); err == nil {
		t.Fatal("offline redispatch reported success")
	}
	mid, _ := h.load()
	if mid.Stages[1].VerifyGeneration != oldGen+1 {
		t.Fatalf("generation = %d, want %d", mid.Stages[1].VerifyGeneration, oldGen+1)
	}
	for _, seat := range mid.Stages[1].VerifySeats {
		if seat.State != assistantwire.RolePipelineSeatStatePending || seat.SessionID != "" {
			t.Fatalf("seat not reset: %+v", seat)
		}
	}
	h.mu.Lock()
	released := append([]assistantwire.RolePipelineVerifySeat(nil), h.released...)
	h.mu.Unlock()
	if len(released) != 2 || released[0].SessionID != "old-qa" || released[1].SessionID != "old-sec" {
		t.Fatalf("old seats released = %+v", released)
	}
	op := mid.RecoveryOps[findRecoveryOp(mid, "par-retry")]
	if len(op.RetiredSeats) != 2 || op.StageGeneration != oldGen+1 {
		t.Fatalf("pending op did not persist isolation: %+v", op)
	}
	// An in-flight start from the previous generation can never claim a new seat.
	if sameParallelSeat(oldDoc, mid, assistantwire.CollaborationRoleSlug("@qa")) {
		t.Fatal("old generation seat matched the new dispatch")
	}
	// The pending retry resumes with the same effect key once the node is available again.
	h.setSideEffect(nil)
	if err := ReconcileRecovery(ctx, h, "t1", now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	keys := append([]string(nil), h.redispatchKeys...)
	h.mu.Unlock()
	if len(keys) != 2 || keys[0] != keys[1] || keys[0] != op.EffectKey {
		t.Fatalf("retry keys = %v, want stable %q", keys, op.EffectKey)
	}
	done, _ := h.load()
	if doneOp := done.RecoveryOps[findRecoveryOp(done, "par-retry")]; doneOp.Pending || done.Stages[1].VerifyGeneration != oldGen+1 {
		t.Fatalf("completed parallel retry = %+v gen=%d", doneOp, done.Stages[1].VerifyGeneration)
	}
}

type recoveryDeliveryStore struct {
	*deliveryFixture
	confirmed chan struct{}
}

func (d *recoveryDeliveryStore) Save(ctx context.Context, doc *assistantwire.RolePipeline, rev int64, at time.Time) (*assistantwire.RolePipeline, error) {
	saved, err := d.deliveryFixture.Save(ctx, doc, rev, at)
	if err == nil && doc.Delivery == nil {
		d.confirmed <- struct{}{}
	}
	return saved, err
}

// Exercise the actual asynchronous start and existing-session send paths. The next
// manager can see the newly started worker, which would otherwise attract a send.
func TestRecoveryDeliverySurvivesLostSettlementAcrossRestart(t *testing.T) {
	for _, start := range []bool{true, false} {
		ctx, now := t.Context(), time.Now().UTC()
		p := stoppedStagePipeline(t, now)
		p.State = assistantwire.RolePipelineNeedsUser
		if start {
			p.Current = 1
			p.Stages[p.Current].Worktree = false
		}
		var starts, sends atomic.Int32
		lost := errors.New("lost recovery settlement")
		newHost := func(store *testCASStore, fail bool) *routeHostAdapter {
			delivery := &recoveryDeliveryStore{deliveryFixture: &deliveryFixture{testCASStore: store}, confirmed: make(chan struct{}, 1)}
			delivery.call = func(method string, params, out any) error {
				if method != assistantwire.DeviceSessionSend {
					return errors.New("unexpected device method")
				}
				sends.Add(1)
				return json.Unmarshal([]byte(`{"ok":true}`), out)
			}
			manager := &managerHostAdapter{
				OnFn:       func(context.Context) bool { return true },
				LangFn:     func(context.Context) string { return "en" },
				LogfFn:     t.Logf,
				TitleFn:    func(string) string { return "Test" },
				NotesFn:    func(string) string { return "" },
				DeliveryFn: func(string) DeliveryHost { return delivery },
				UnknownFn:  func(error) bool { return false },
				StartWorkerFn: func(_ context.Context, _ string, _ assistantwire.ResolvedLaunchWire, _, _ any, _, _ string, key proto.StartIdempotencyKey) (proto.Session, error) {
					starts.Add(1)
					return proto.Session{SessionID: "new", MachineID: "box", Agent: "codex"}, nil
				},
			}
			return &routeHostAdapter{
				LoadFn: func(context.Context, string) (*assistantwire.RolePipeline, error) { return store.load() },
				SaveFn: func(_ context.Context, doc *assistantwire.RolePipeline, rev int64, at time.Time) (*assistantwire.RolePipeline, error) {
					if fail && !doc.RecoveryOps[0].CompletedAt.IsZero() {
						return nil, lost
					}
					return store.save(doc, rev, at)
				},
				LangFn:      func(context.Context) string { return "en" },
				TaskFactsFn: func(context.Context, string) TaskFacts { return TaskFacts{} },
				RedispatchKeyedFn: func(ctx context.Context, id string, doc *assistantwire.RolePipeline, key string, at time.Time) error {
					ss, bound := StageSessionFor(doc, doc.Current)
					host := &dispatchTestHost{ManagerHost: manager, active: bound, agent: "codex", session: string(ss.SessionID),
						resolved: assistantwire.ResolvedLaunchWire{Machine: "box", Runtime: "codex", Workdir: "/work", Capability: "workspace"}}
					if err := RedispatchStageWithKey(ctx, host, id, doc, key, at); err != nil {
						return err
					}
					select {
					case <-delivery.confirmed:
						return nil
					case <-time.After(3 * time.Second):
						return errors.New("delivery confirmation timed out")
					}
				},
			}
		}
		store := newTestCASStore(p)
		in := assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionRetryStage, IdempotencyKey: "recover"}
		if _, _, err := Recover(ctx, newHost(store, true), "t1", in, now); !errors.Is(err, lost) {
			t.Fatalf("start=%v settlement error=%v", start, err)
		}
		mid, _ := store.load()
		op := mid.RecoveryOps[0]
		if !op.Pending || op.DeliveryTarget == nil || (op.DeliveryTarget.SessionID == "") != start ||
			op.DeliveredAt.IsZero() || op.DeliveredSession == "" || !StageBoundToAgent(mid, "box", op.DeliveredSession) || mid.Delivery != nil {
			t.Fatalf("start=%v lost delivery receipt %+v", start, op)
		}
		restarted := newTestCASStore(mid)
		next := newHost(restarted, false)
		if err := ReconcileRecovery(ctx, next, "t1", now.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		final, replay, err := Recover(ctx, next, "t1", in, now.Add(2*time.Minute))
		if err != nil || !replay || HasPendingRecovery(final) || final.RecoveryOps[0].CompletedAt.IsZero() {
			t.Fatalf("start=%v op=%+v replay=%v err=%v", start, final, replay, err)
		}
		if start && (starts.Load() != 1 || sends.Load() != 0) || !start && (starts.Load() != 0 || sends.Load() != 1) {
			t.Fatalf("start=%v starts=%d sends=%d", start, starts.Load(), sends.Load())
		}
	}
}

// Lose the process immediately after the claim commits. No callback from
// the original manager is allowed to start a worker after this point.
type crashAfterStageClaim struct {
	*deliveryFixture
	crashed error
}

func (d *crashAfterStageClaim) Save(ctx context.Context, p *assistantwire.RolePipeline, rev int64, now time.Time) (*assistantwire.RolePipeline, error) {
	if _, err := d.deliveryFixture.Save(ctx, p, rev, now); err != nil {
		return nil, err
	}
	return nil, d.crashed
}

func TestRecoveryRestartBetweenClaimAndStartRPC(t *testing.T) {
	ctx, now := t.Context(), time.Now().UTC()
	for _, action := range []assistantwire.RolePipelineRecoveryAction{assistantwire.RolePipelineRecoveryActionRetryStage, assistantwire.RolePipelineRecoveryActionUnblock} {
		t.Run(string(action), func(t *testing.T) {
			p := stoppedStagePipeline(t, now)
			p.State, p.Current = assistantwire.RolePipelineNeedsUser, 1
			p.StageSessions[0].Cwd = "/work"
			p.Stages[p.Current].Worktree = false
			pendingAction(t, p, action, TaskFacts{}, now)
			key := p.RecoveryOps[0].EffectKey
			var starts, sends atomic.Int32
			manager := func(h DeliveryHost) *dispatchTestHost {
				return &dispatchTestHost{
					resolved: assistantwire.ResolvedLaunchWire{Machine: "box", Runtime: "codex", Workdir: "/work", Capability: "workspace"},
					ManagerHost: &managerHostAdapter{
						OnFn:       func(context.Context) bool { return true },
						LangFn:     func(context.Context) string { return "en" },
						TitleFn:    func(string) string { return "Test" },
						NotesFn:    func(string) string { return "" },
						UnknownFn:  func(error) bool { return false },
						LogfFn:     t.Logf,
						DeliveryFn: func(string) DeliveryHost { return h },
						StartWorkerFn: func(_ context.Context, _ string, launch assistantwire.ResolvedLaunchWire, _, _ any, _, _ string, got proto.StartIdempotencyKey) (proto.Session, error) {
							starts.Add(1)
							if string(got) != key || launch.Workdir != "/work" || launch.Machine != "box" {
								t.Errorf("replayed a different start: key=%s launch=%+v", got, launch)
							}
							return proto.Session{MachineID: "box", SessionID: "new", Agent: "codex"}, nil
						},
					},
				}
			}
			original := &crashAfterStageClaim{deliveryFixture: &deliveryFixture{testCASStore: newTestCASStore(p)}, crashed: errors.New("lost after save")}
			if err := RedispatchStageWithKey(ctx, manager(original), "t1", p, key, now); !errors.Is(err, original.crashed) {
				t.Fatal(err)
			}
			snapshot, _ := original.load()
			if snapshot.Delivery == nil || snapshot.Delivery.StartFrom == nil || !snapshot.Delivery.StartAttemptedAt.IsZero() ||
				!snapshot.RecoveryOps[0].Pending || !snapshot.RecoveryOps[0].CompletedAt.IsZero() || starts.Load() != 0 {
				t.Fatalf("unexpected execution before restart: %+v", snapshot)
			}
			store := newTestCASStore(snapshot)
			recovery := &recoveryFixture{testCASStore: store, lang: "en"}
			in := assistantwire.RolePipelineRecoverRequest{IdempotencyKey: "pending", Action: action}
			if _, replay, err := Recover(ctx, recovery, "t1", in, now.Add(time.Minute)); !errors.Is(err, ErrConflict) || replay {
				t.Fatalf("unsubmitted claim replay=%t err=%v", replay, err)
			}
			if err := ReconcileRecovery(ctx, recovery, "t1", now.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
			if waiting, _ := store.load(); !waiting.RecoveryOps[0].Pending {
				t.Fatal("a delivery claim alone settled recovery")
			}
			worker := &recoveryDeliveryStore{deliveryFixture: &deliveryFixture{testCASStore: store}, confirmed: make(chan struct{}, 1)}
			worker.call = func(method string, params, out any) error {
				if method != proto.MethodStartStatus {
					sends.Add(1)
					return errors.New("unexpected send")
				}
				if string(params.(proto.StartStatusParams).IdempotencyKey) != key {
					t.Fatal("queried the wrong start")
				}
				*out.(*proto.StartStatus) = proto.StartStatus{State: proto.StartStatusUnknown}
				return nil
			}
			if err := ReconcileDelivery(ctx, worker, snapshot, now.Add(6*time.Minute), manager(worker)); err != nil {
				t.Fatal(err)
			}
			select {
			case <-worker.confirmed:
			case <-time.After(3 * time.Second):
				t.Fatal("replayed start did not commit")
			}
			confirmed, _ := store.load()
			if confirmed.Delivery != nil || confirmed.RecoveryOps[0].DeliveredSession != "new" || confirmed.RecoveryOps[0].DeliveredAt.IsZero() {
				t.Fatalf("missing worker receipt: %+v", confirmed)
			}
			restarted := &recoveryFixture{testCASStore: newTestCASStore(confirmed), lang: "en"}
			if err := ReconcileRecovery(ctx, restarted, "t1", now.Add(7*time.Minute)); err != nil {
				t.Fatal(err)
			}
			done, replay, err := Recover(ctx, restarted, "t1", in, now.Add(8*time.Minute))
			if err != nil || !replay || done.RecoveryOps[0].Pending || done.RecoveryOps[0].CompletedAt.IsZero() ||
				starts.Load() != 1 || sends.Load() != 0 || restarted.redispatch != 0 || recovery.redispatch != 0 {
				t.Fatalf("replay=%t starts=%d sends=%d err=%v", replay, starts.Load(), sends.Load(), err)
			}
		})
	}
}

func TestRecoveryUnknownAttemptNeverClaimsSuccess(t *testing.T) {
	ctx, now := t.Context(), time.Now().UTC()
	for _, legacy := range []bool{false, true} {
		p := stoppedStagePipeline(t, now)
		p.Current = 1
		pendingAction(t, p, assistantwire.RolePipelineRecoveryActionRetryStage, TaskFacts{}, now)
		op := &p.RecoveryOps[0]
		target := assistantwire.RolePipelineStageSession{MachineID: "box", StageIndex: 1, At: now}
		op.DeliveryTarget = &target
		p.Delivery = &assistantwire.RoleStageDelivery{Key: proto.StartIdempotencyKey(op.EffectKey), Target: target, PriorState: p.State,
			StartFrom: &p.StageSessions[0], StartAttemptedAt: now}
		if legacy {
			op.Pending, op.CompletedAt = false, now
			p.Delivery.StartFrom = nil
		}
		store := newTestCASStore(p)
		h := &deliveryFixture{testCASStore: store}
		recovery := &recoveryFixture{testCASStore: store, lang: "en"}
		in := assistantwire.RolePipelineRecoverRequest{IdempotencyKey: "pending", Action: op.Action}
		safe := false
		h.call = func(method string, params, out any) error {
			if method != proto.MethodStartStatus {
				t.Fatal("unexpected side effect")
			}
			*out.(*proto.StartStatus) = proto.StartStatus{State: proto.StartStatusUnknown, RetrySafe: safe}
			return nil
		}
		if err := ReconcileDelivery(ctx, h, p, now.Add(6*time.Minute), &dispatchTestHost{}); err != nil {
			t.Fatal(err)
		}
		if _, replay, err := Recover(ctx, recovery, "t1", in, now.Add(7*time.Minute)); !errors.Is(err, ErrConflict) || replay {
			t.Fatalf("legacy=%v unknown attempt replay=%t err=%v", legacy, replay, err)
		}
		waiting, _ := store.load()
		if waiting.Delivery == nil {
			t.Fatal("ambiguous start dropped")
		}
		if !legacy {
			// Expiry on the manager's clock does not prove absence on the
			// computer. No transport rotation or replay is allowed yet.
			if err := ReconcileDelivery(ctx, h, waiting, now.Add(proto.StartIdempotencyKeep+time.Minute), &dispatchTestHost{}); err != nil {
				t.Fatal(err)
			}
			unknown, _ := store.load()
			if unknown.Delivery == nil || unknown.Delivery.StartKey != "" || !unknown.RecoveryOps[0].Pending || !unknown.RecoveryOps[0].CompletedAt.IsZero() {
				t.Fatalf("unknown start lost its pending attempt: %+v", unknown)
			}
			continue
		}
		safe = true
		if err := ReconcileDelivery(ctx, h, waiting, now.Add(proto.StartIdempotencyKeep+time.Minute), &dispatchTestHost{}); err != nil {
			t.Fatal(err)
		}
		failed, _ := store.load()
		if failed.Delivery != nil || failed.State != assistantwire.RolePipelineNeedsUser || !failed.RecoveryOps[0].Stale || !failed.RecoveryOps[0].CompletedAt.IsZero() {
			t.Fatalf("legacy=%v unexecuted outcome %+v", legacy, failed)
		}
		if _, replay, err := Recover(ctx, recovery, "t1", in, now.Add(proto.StartIdempotencyKeep+2*time.Minute)); !errors.Is(err, ErrConflict) || replay {
			t.Fatalf("legacy=%v confirmed miss replay=%t err=%v", legacy, replay, err)
		}
	}
}

func TestRecoverConcurrentSameKeyReturnsReplayNotConflict(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	base := stoppedStagePipeline(t, now)
	base.State = assistantwire.RolePipelineNeedsUser
	h := &recoveryFixture{testCASStore: newTestCASStore(base), lang: "en", facts: TaskFacts{Lang: "en"}}
	h.rev, h.doc.Revision = 1, 1
	var wg sync.WaitGroup
	errs := make([]error, 8)
	replayed := make([]bool, 8)
	for i := range 8 {
		wg.Go(func() {
			_, replayed[i], errs[i] = Recover(ctx, h, "t1",
				assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionUnblock, ExpectedRevision: 1, IdempotencyKey: "same"}, now)
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("call %d err = %v (replayed=%v)", i, err, replayed[i])
		}
	}
	final, _ := h.load()
	if len(final.RecoveryOps) != 1 || final.RecoveryOps[0].Pending || final.State != assistantwire.RolePipelineRunning {
		t.Fatalf("concurrent final doc = %+v ops=%+v", final, final.RecoveryOps)
	}
	// A different key with the same old revision is a stale revision conflict.
	if _, _, err := Recover(ctx, h, "t1", assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionArchive, ExpectedRevision: 1, IdempotencyKey: "other"}, now); !errors.Is(err, ErrStaleRevision) {
		t.Fatalf("stale concurrent key err = %v", err)
	}
}
