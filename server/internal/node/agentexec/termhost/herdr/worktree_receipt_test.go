package herdr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type coreCheckoutNode struct{ localws.Host }

func (coreCheckoutNode) RealPath(path string) (string, error) {
	return filepath.EvalSymlinks(path)
}

func (coreCheckoutNode) WorktreeOpened(context.Context, host.Host, *host.Created) {}
func (coreCheckoutNode) PaneID(pane string) string                                { return pane }
func (coreCheckoutNode) VisiblePath(path string) string                           { return path }

// Construct a fresh receipt reader and host for every attempt.
func coreCheckout(t *testing.T) (*fakeHC, string, func() (proto.WorktreeCreateResult, error)) {
	t.Helper()
	ctx, source := t.Context(), t.TempDir()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"-c", "user.name=Example", "-c", "user.email=me@example.com", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "Initial"},
	} {
		if _, err := localws.Git(ctx, source, args...); err != nil {
			t.Fatal(err)
		}
	}
	repo, err := localws.RepoAt(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	hc := newFakeHC(t)
	hc.mu.Lock()
	hc.doc = appDoc(source)
	hc.mu.Unlock()
	in := localws.WorktreeCreateParams{ForAgent: true, Cwd: source, Path: filepath.Join(home, "checkout"), Branch: "stage", WorkspaceKey: "worker"}
	return hc, in.Path, func() (proto.WorktreeCreateResult, error) {
		n := localws.New(&localws.State{}, home, home, nil, false, coreCheckoutNode{})
		return n.CreateFixedWorktree(ctx, hcHost(hc), "", repo, in)
	}
}

// Exercise the real CoreHost and line protocol. The fake server has created
// the terminal by the time it drops or corrupts the terminal.run reply.
func TestHerdrCoreWorktreeLostOpenReplyDoesNotRunAgain(t *testing.T) {
	for _, scenario := range []string{"EOF", "decode-envelope", "decode-result"} {
		t.Run(scenario, func(t *testing.T) {
			hc, path, create := coreCheckout(t)
			hc.mu.Lock()
			hc.runReply = func(c net.Conn, id json.RawMessage) {
				switch scenario {
				case "decode-envelope":
					_, _ = fmt.Fprintln(c, "{")
				case "decode-result":
					_, _ = fmt.Fprintf(c, "{\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":false}\n", id)
				}
			}
			hc.mu.Unlock()
			for attempt := range 3 {
				got, err := create()
				var pending *rpc.Error
				if got.Path != "" || !errors.As(err, &pending) || pending.Code != "worktree_receipt_pending" {
					t.Fatalf("attempt %d: got %+v, err=%v", attempt, got, err)
				}
			}
			hc.mu.Lock()
			defer hc.mu.Unlock()
			if hc.ran != 1 || len(hc.terms) != 1 || hc.terms[0]["cwd"] != path {
				t.Fatalf("terminal.run executions=%d, terminals=%+v", hc.ran, hc.terms)
			}
		})
	}
}

// A valid terminal.run response can omit argv. The shell is already live.
// Only a confirmed close permits one new terminal on the next node process.
func TestHerdrCoreWorktreeMissingArgvCleanup(t *testing.T) {
	for _, scenario := range []string{"failed", "live", "empty", "wrong-address", "invalid-address", "finished", "not-found"} {
		t.Run(scenario, func(t *testing.T) {
			hc, path, create := coreCheckout(t)
			hc.mu.Lock()
			hc.runReply = func(c net.Conn, id json.RawMessage) {
				hc.mu.Lock()
				hc.runReply = nil
				hc.mu.Unlock()
				address := "t101"
				if scenario == "invalid-address" {
					address = " t101 "
				}
				hc.write(c, map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"address": address, "cwd": path, "state": "live"}})
			}
			hc.mu.Unlock()
			hc.handle("terminal.kill", func(p map[string]any) any {
				if p["terminal"] != "t101" {
					t.Errorf("unexpected cleanup target: %v", p["terminal"])
				}
				switch scenario {
				case "finished", "not-found":
					hc.setTerminals()
					if scenario == "not-found" {
						return hcFail{"not_found"}
					}
					return map[string]any{"address": "t101", "state": "finished"}
				case "live":
					return map[string]any{"address": "t101", "state": "live"}
				case "empty":
					return map[string]any{}
				case "wrong-address":
					return map[string]any{"address": "t102", "state": "finished"}
				default:
					return hcFail{"unavailable"}
				}
			})
			retry := scenario == "finished" || scenario == "not-found"
			for attempt := range 3 {
				got, err := create()
				if retry && attempt > 0 {
					if err != nil || got.Path != path || got.Pane != "herdr-core:t102" {
						t.Fatalf("attempt %d: expected the replacement terminal, got %+v, err=%v", attempt, got, err)
					}
				} else {
					var pending *rpc.Error
					if got.Path != "" || !errors.As(err, &pending) || pending.Code != "worktree_receipt_pending" {
						t.Fatalf("attempt %d: expected pending, got %+v, err=%v", attempt, got, err)
					}
				}
			}
			kills := 1
			if scenario == "invalid-address" {
				kills = 0
			}
			if got := hc.trace("terminal.kill"); len(got) != kills {
				t.Fatalf("unexpected cleanup: %v", got)
			}
			want := 1
			if retry {
				want = 2
			}
			hc.mu.Lock()
			defer hc.mu.Unlock()
			if hc.ran != want || len(hc.terms) != 1 || hc.terms[0]["address"] != fmt.Sprintf("t%d", 100+want) {
				t.Fatalf("terminal.run executions=%d, terminals=%+v", hc.ran, hc.terms)
			}
		})
	}
}
