package rolepipeline

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// unreadableOnce is a recovery's delivery store whose task facts cannot be read for the first failures reads.
type unreadableOnce struct {
	*recoveryDeliveryStore
	failures atomic.Int32
}

func (d *unreadableOnce) TaskFactsFor(context.Context) TaskFacts {
	if d.failures.Add(-1) >= 0 {
		return TaskFacts{ReadFailed: true}
	}
	return TaskFacts{}
}

// unreadableRig is a pipeline whose stage waits for the owner, with a recovery host that reads the task, a manager
// whose handoff reads it again through the delivery store (failing the first failures reads), receipts applied and
// saved through ApplyReceipt, and a count of the workers it starts.
type unreadableRig struct {
	store    *testCASStore
	host     *routeHostAdapter
	starts   atomic.Int32
	mu       sync.Mutex
	receipts int
}

func newUnreadableRig(t *testing.T, failures int32) *unreadableRig {
	t.Helper()
	now := time.Now().UTC()
	p := stoppedStagePipeline(t, now)
	p.State, p.Current = assistantwire.RolePipelineNeedsUser, 1
	p.Stages[p.Current].Worktree = false
	r := &unreadableRig{store: newTestCASStore(p)}
	delivery := &unreadableOnce{recoveryDeliveryStore: &recoveryDeliveryStore{deliveryFixture: &deliveryFixture{testCASStore: r.store},
		confirmed: make(chan struct{}, 1)}}
	delivery.failures.Store(failures)
	manager := &managerHostAdapter{
		OnFn:       func(context.Context) bool { return true },
		LangFn:     func(context.Context) string { return "en" },
		LogfFn:     t.Logf,
		TitleFn:    func(string) string { return "Test" },
		NotesFn:    func(string) string { return "" },
		DeliveryFn: func(string) DeliveryHost { return delivery },
		UnknownFn:  func(error) bool { return false },
		// Receipts are applied and saved, so a blocked stage would make a pending recovery stale, as in production.
		ApplyReceiptFn: func(_ context.Context, _ string, in assistantwire.RolePipelineReceipt, expected int64, now time.Time) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
			r.mu.Lock()
			r.receipts++
			r.mu.Unlock()
			return ApplyReceipt(r.store.load, r.store.save, in, expected, now)
		},
		StartWorkerFn: func(context.Context, string, assistantwire.ResolvedLaunchWire, any, any, string, string, proto.StartIdempotencyKey) (proto.Session, error) {
			r.starts.Add(1)
			return proto.Session{SessionID: "new", MachineID: "box", Agent: "codex"}, nil
		},
	}
	r.host = &routeHostAdapter{
		LoadFn: func(context.Context, string) (*assistantwire.RolePipeline, error) { return r.store.load() },
		SaveFn: func(_ context.Context, doc *assistantwire.RolePipeline, rev int64, at time.Time) (*assistantwire.RolePipeline, error) {
			return r.store.save(doc, rev, at)
		},
		LangFn:      func(context.Context) string { return "en" },
		TaskFactsFn: func(context.Context, string) TaskFacts { return TaskFacts{} }, // recovery's own read passes
		RedispatchKeyedFn: func(ctx context.Context, id string, doc *assistantwire.RolePipeline, key string, at time.Time) error {
			ss, bound := StageSessionFor(doc, doc.Current)
			h := &dispatchTestHost{ManagerHost: manager, active: bound, agent: "codex", session: string(ss.SessionID),
				resolved: assistantwire.ResolvedLaunchWire{Machine: "box", Runtime: "codex", Workdir: "/work", Capability: "workspace"}}
			if err := RedispatchStageWithKey(ctx, h, id, doc, key, at); err != nil {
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
	return r
}

func (r *unreadableRig) blocked() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.receipts
}

// An owner's retry reads the task, and the handoff it keys then cannot: the retry reports the read and stays pending,
// nothing starts and the stage records no blocked receipt, and the owner's next retry starts the stage.
func TestKeyedRetryStaysPendingWhenTheHandoffCannotReadTheTask(t *testing.T) {
	ctx, now := t.Context(), time.Now().UTC()
	r := newUnreadableRig(t, 1)
	in := assistantwire.RolePipelineRecoverRequest{Action: assistantwire.RolePipelineRecoveryActionRetryStage, IdempotencyKey: "retry"}
	if _, _, err := Recover(ctx, r.host, "t1", in, now); !errors.Is(err, ErrTaskFactsUnavailable) {
		t.Fatalf("retry while the handoff cannot read the task: %v", err)
	}
	mid, _ := r.store.load()
	i := findRecoveryOp(mid, "retry")
	if i < 0 || !mid.RecoveryOps[i].Pending || mid.RecoveryOps[i].Stale || r.starts.Load() != 0 || r.blocked() != 0 {
		t.Fatalf("after the unreadable handoff: op %d %+v, starts %d, receipts %d", i, mid.RecoveryOps, r.starts.Load(), r.blocked())
	}
	final, _, err := Recover(ctx, r.host, "t1", in, now.Add(time.Minute))
	if err != nil || r.starts.Load() != 1 || HasPendingRecovery(final) {
		t.Fatalf("the owner's next retry: err %v, starts %d, pending %v", err, r.starts.Load(), final != nil && HasPendingRecovery(final))
	}
}

// An owner's resume reads the task, and its handoff then cannot: the resume reports the read and its operation stays
// pending with nothing started. A resume makes a fresh key each time, so it is the periodic sweep that retries the
// operation (as it does when the resume's own read fails): a sweep while the task still cannot be read leaves it
// pending, the first sweep after the task reads again starts the stage once, and the next starts nothing more.
func TestSweepStartsAResumeWhoseHandoffCannotReadTheTask(t *testing.T) {
	ctx, now := t.Context(), time.Now().UTC()
	r := newUnreadableRig(t, 2)
	if _, err := Resume(ctx, r.host, "t1", now); !errors.Is(err, ErrTaskFactsUnavailable) {
		t.Fatalf("resume while the handoff cannot read the task: %v", err)
	}
	for i, want := range []int32{0, 1, 1} {
		err := ReconcileRecovery(ctx, r.host, "t1", now.Add(time.Duration(i+1)*time.Minute))
		cur, _ := r.store.load()
		if r.starts.Load() != want || HasPendingRecovery(cur) != (want == 0) || r.blocked() != 0 || (err != nil) != (want == 0) {
			t.Fatalf("sweep %d: err %v, starts %d (want %d), pending %v, receipts %d", i+1, err, r.starts.Load(), want, HasPendingRecovery(cur), r.blocked())
		}
	}
	if final, _ := r.store.load(); final.State == assistantwire.RolePipelineNeedsUser {
		t.Fatalf("after the sweeps the stage still waits for the owner")
	}
}
