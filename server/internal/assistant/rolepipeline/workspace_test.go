package rolepipeline

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func claimTestCheckout(t *testing.T) (*deliveryFixture, *assistantwire.RolePipeline, *DispatchPlan) {
	t.Helper()
	now := time.Now().UTC()
	p := stoppedStagePipeline(t, now)
	p.Current = 1
	p.Stages[p.Current].Worktree = true
	p.StageSessions[0].Cwd = "/source"
	from := p.StageSessions[0]
	target := assistantwire.RolePipelineStageSession{StageIndex: p.Current, MachineID: "box", Worktree: true, Cwd: from.Cwd}
	h := &deliveryFixture{testCASStore: newTestCASStore(p)}
	claimed, err := claimStageDelivery(t.Context(), h, p, target, "", "", now, from)
	if err != nil {
		t.Fatal(err)
	}
	return h, claimed, &DispatchPlan{StageIndex: p.Current, Prev: from, Target: target, Launch: StageLaunch{Runtime: "codex", Worktree: true},
		Resolved: assistantwire.ResolvedLaunchWire{Machine: "box", Runtime: "codex", Workdir: from.Cwd}}
}

func TestWorkspaceLegacyFirstRequestAndUnconfirmedReplay(t *testing.T) {
	for _, scenario := range []string{"success", "lost-reply", "path-taken"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			store, doc, plan := claimTestCheckout(t)
			var creates, launches atomic.Int32
			finished := make(chan bool, 2)
			call := func(_ context.Context, _ string, method string, params, out any) error {
				switch method {
				case assistantwire.DeviceWorktreePrepare:
					*out.(*proto.WorktreePrepare) = proto.WorktreePrepare{Path: "/trees"}
					return nil
				case assistantwire.DeviceWorktreeCreate:
					in := params.(map[string]any)
					if _, ok := in["workspace_key"]; ok {
						t.Error("sent a receipt key to an old node")
					}
					current, _ := store.load()
					if current.Delivery.WorkspaceProtocol != assistantwire.WorkspaceLegacy {
						t.Error("unkeyed request escaped its durable guard")
					}
					creates.Add(1)
					switch scenario {
					case "lost-reply":
						return context.DeadlineExceeded
					case "path-taken":
						return &rpc.Error{Code: proto.CodeWorktreePathTaken, Message: "occupied"}
					}
					*out.(*proto.WorktreeCreateResult) = proto.WorktreeCreateResult{Path: "/trees/stage", Branch: "stage"}
					return nil
				default:
					t.Errorf("unexpected RPC: %s", method)
					return errors.New("unexpected RPC")
				}
			}
			manager := &managerHostAdapter{
				DeliveryFn: func(string) DeliveryHost { return store },
				LogfFn:     func(string, ...any) { finished <- false },
				LangFn:     func(context.Context) string { return "en" },
				TitleFn:    func(string) string { return "Check" },
				NotesFn:    func(string) string { return "" },
				UnknownFn:  func(error) bool { return false },
				NewWorktreeFn: func(ctx context.Context, _ string, _ int, machine, cwd string, permit WorkspacePermit) (string, error) {
					result, err := NewAgentWorktree(ctx, call, machine, cwd, "stage", "", false, permit)
					return result.Path, err
				},
				StartWorkerFn: func(_ context.Context, _ string, launch assistantwire.ResolvedLaunchWire, _, _ any, _, _ string, _ proto.StartIdempotencyKey) (proto.Session, error) {
					launches.Add(1)
					if launch.Workdir != "/trees/stage" {
						t.Errorf("launch path %q", launch.Workdir)
					}
					finished <- true
					return proto.Session{}, context.DeadlineExceeded
				},
			}
			StartWorkerAsync(ctx, manager, "t1", doc, plan)
			select {
			case launched := <-finished:
				if launched != (scenario == "success") {
					t.Fatalf("unexpected launch=%v", launched)
				}
			case <-time.After(4 * time.Second):
				t.Fatal("no workspace response")
			}
			saved, _ := store.load()
			if creates.Load() != 1 || saved.Delivery == nil || saved.Delivery.WorkspaceProtocol != assistantwire.WorkspaceLegacy {
				t.Fatalf("lost unkeyed attempt: %+v", saved.Delivery)
			}
			if scenario == "success" {
				if launches.Load() != 1 || saved.Delivery.WorkspaceReadyAt.IsZero() {
					t.Fatal("first legacy checkout did not launch")
				}
				return
			}
			restarted := &deliveryFixture{testCASStore: newTestCASStore(saved), call: func(string, any, any) error {
				t.Fatal("an unconfirmed unkeyed checkout should not rotate the transport")
				return nil
			}}
			if err := ReconcileDelivery(ctx, restarted, saved, time.Now().Add(2*proto.StartIdempotencyKeep), manager); err != nil {
				t.Fatal(err)
			}
			after, _ := restarted.load()
			if creates.Load() != 1 || launches.Load() != 0 || after.Delivery == nil || after.Delivery.WorkspaceKey != saved.Delivery.WorkspaceKey ||
				!after.Delivery.WorkspaceReadyAt.IsZero() || !after.Delivery.StartAttemptedAt.IsZero() || len(after.Attempts) != len(doc.Attempts) {
				t.Fatalf("legacy replay created or settled an unconfirmed checkout: %+v", after)
			}
		})
	}
}

func TestWorkspaceReceiptProtocolCannotDowngrade(t *testing.T) {
	ctx := t.Context()
	store, doc, _ := claimTestCheckout(t)
	if err := claimStartStep(ctx, store, doc, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	available, supported := true, true
	creates := 0
	call := func(_ context.Context, _ string, method string, params, out any) error {
		if method == assistantwire.DeviceWorktreePrepare {
			if !available {
				return errors.New("unsupported method")
			}
			*out.(*proto.WorktreePrepare) = proto.WorktreePrepare{Path: "/trees", WorkspaceReceipts: supported}
			return nil
		}
		creates++
		if method != assistantwire.DeviceWorktreeCreate || params.(map[string]any)["workspace_key"] != doc.Delivery.WorkspaceKey {
			t.Fatal("wrong keyed creation")
		}
		return context.DeadlineExceeded
	}
	run := func() error {
		p, _ := store.load()
		_, err := NewAgentWorktree(ctx, call, "box", "/source", "stage", "", false, checkoutPermit(ctx, store, p))
		return err
	}
	if err := run(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	supported = false
	if err := run(); !errors.Is(err, errWorkspaceUnconfirmed) {
		t.Fatalf("downgraded to an unkeyed write: %v", err)
	}
	available = false
	if err := run(); !errors.Is(err, errWorkspaceUnconfirmed) || creates != 1 {
		t.Fatalf("lost capability check: err=%v, creates=%d", err, creates)
	}
	available, supported = true, true
	if err := run(); !errors.Is(err, context.DeadlineExceeded) || creates != 2 {
		t.Fatalf("same key unavailable after capability restored: err=%v creates=%d", err, creates)
	}
}
