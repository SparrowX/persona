package local

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

func TestAgentWorktreeReceiptRejectsDisplacedCreator(t *testing.T) {
	for _, reserve := range []bool{false, true} {
		name := "native"
		if reserve {
			name = "direct"
		}
		t.Run(name, func(t *testing.T) {
			home, source := workspaceTemp(t), workspaceRemote(t, "main")
			in := WorktreeCreateParams{Cwd: source, Branch: "stage", Path: filepath.Join(home, "tree"), ForAgent: true, WorkspaceKey: "first"}
			call := func(req WorktreeCreateParams, create checkoutStep) (proto.WorktreeCreateResult, error) {
				return New(&State{}, home, home, nil, false, testHost{}).CreateWorktreeOnce(t.Context(), req, reserve, create)
			}
			lost := errors.New("interrupted before creation")
			_, err := call(in, func() (proto.WorktreeCreateResult, error) {
				return proto.WorktreeCreateResult{}, lost
			})
			if !errors.Is(err, lost) {
				t.Fatal(err)
			}
			other := in
			other.WorkspaceKey = "second"
			result, err := call(other, func() (proto.WorktreeCreateResult, error) {
				workspaceGit(t, source, "worktree", "add", "-b", in.Branch, "--", in.Path)
				return proto.WorktreeCreateResult{Path: in.Path, Branch: in.Branch, WorkspaceID: "second"}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			unexpected := func() (proto.WorktreeCreateResult, error) {
				t.Fatal("repeated physical creation")
				return proto.WorktreeCreateResult{}, nil
			}
			got, err := call(in, unexpected)
			var refusal *rpc.Error
			if got.Path != "" || !errors.As(err, &refusal) || refusal.Code != proto.CodeWorktreePathTaken {
				t.Fatalf("first intent adopted another operation's tree: %+v, %v", got, err)
			}
			if replay, err := call(other, unexpected); err != nil || replay != result {
				t.Fatalf("creator lost its receipt: %+v, %v", replay, err)
			}
		})
	}
}

func assertWorktreePending(t *testing.T, result proto.WorktreeCreateResult, err error) {
	t.Helper()
	var reply *rpc.Error
	if result.Path != "" || !errors.As(err, &reply) || reply.Code != "worktree_receipt_pending" || !bytes.Contains(reply.Data, []byte(`"delivered":"unknown"`)) {
		t.Fatalf("expected pending checkout, got %+v, %v", result, err)
	}
}

func TestAgentWorktreeReceiptWaitsForMaterialization(t *testing.T) {
	home, source := workspaceTemp(t), workspaceRemote(t, "main")
	in := WorktreeCreateParams{Cwd: source, Branch: "stage", Path: filepath.Join(home, "checkout"), ForAgent: true, WorkspaceKey: "cow"}
	call := func(create checkoutStep) (proto.WorktreeCreateResult, error) {
		return New(&State{}, home, home, nil, false, testHost{}).CreateWorktreeOnce(t.Context(), in, true, create)
	}
	stop := errors.New("interrupted copy-on-write checkout")
	_, err := call(func() (proto.WorktreeCreateResult, error) {
		workspaceGit(t, source, "worktree", "add", "--no-checkout", "-b", in.Branch, "--", in.Path)
		return proto.WorktreeCreateResult{}, stop
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	unexpected := func() (proto.WorktreeCreateResult, error) {
		t.Fatal("repeated physical creation")
		return proto.WorktreeCreateResult{}, nil
	}
	result, err := call(unexpected)
	assertWorktreePending(t, result, err)
	workspaceGit(t, in.Path, "read-tree", "HEAD")
	result, err = call(unexpected)
	assertWorktreePending(t, result, err)
	if err := os.WriteFile(filepath.Join(in.Path, "file.txt"), []byte("wrong contents\n"), 0600); err != nil {
		t.Fatal(err)
	}
	result, err = call(unexpected)
	assertWorktreePending(t, result, err)
	workspaceGit(t, in.Path, "checkout-index", "--force", "--all")
	result, err = call(unexpected)
	if err != nil || result.Path != in.Path || result.Branch != in.Branch {
		t.Fatalf("completed checkout not recognized: %+v, %v", result, err)
	}
}

type retryWorkspaceHost struct {
	host.Host
	host.Launcher
	calls int
}

func (*retryWorkspaceHost) Kind() string { return host.Herdr }

func (h *retryWorkspaceHost) CreateSpace(context.Context, string, string) (*host.Created, error) {
	h.calls++
	if h.calls == 1 {
		return nil, host.Mark(errors.New("terminal unavailable"), host.ErrNotDelivered)
	}
	return &host.Created{SpaceID: "opened", SlotID: "tab"}, nil
}

func TestAgentWorktreeReceiptRetriesTerminalAlone(t *testing.T) {
	ctx := t.Context()
	home, source := workspaceTemp(t), workspaceRemote(t, "main")
	in := WorktreeCreateParams{Cwd: source, Branch: "stage", Path: filepath.Join(home, "checkout"), ForAgent: true, WorkspaceKey: "terminal"}
	repo, err := RepoAt(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	trace := filepath.Join(home, "commands")
	t.Setenv("GIT_TRACE2_EVENT", trace)
	terminal := &retryWorkspaceHost{}
	call := func() (proto.WorktreeCreateResult, error) {
		n := New(&State{}, home, home, nil, false, linkedHomeHost{})
		return n.CreateFixedWorktree(ctx, terminal, "source", repo, in)
	}
	result, err := call()
	assertWorktreePending(t, result, err)
	raw, err := os.ReadFile(filepath.Join(home, "task-workspaces", "checkout-"+taskworkspace.Hash(in.WorkspaceKey)+".json"))
	var receipt checkoutReceipt
	if err != nil || json.Unmarshal(raw, &receipt) != nil || !receipt.FilesReady || !receipt.NeedsTerminal || receipt.OpeningTerminal || receipt.Result.WorkspaceID != "" {
		t.Fatalf("checkout and terminal were not settled separately: %+v, %v", receipt, err)
	}
	for range 2 {
		result, err = call()
		if err != nil || result.WorkspaceID != "opened" || result.Path != in.Path || terminal.calls != 2 {
			t.Fatalf("replayed terminal: %+v, calls=%d, err=%v", result, terminal.calls, err)
		}
	}
	events, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, line := range bytes.Split(events, []byte("\n")) {
		var event struct {
			Event string
			Argv  []string
		}
		if json.Unmarshal(line, &event) != nil || event.Event != "start" {
			continue
		}
		for i, arg := range event.Argv {
			if arg == "worktree" && i+1 < len(event.Argv) && event.Argv[i+1] == "add" {
				count++
			}
		}
	}
	if count != 1 {
		t.Fatalf("expected one physical worktree creation, got %d", count)
	}
}

func TestAgentWorktreeReceiptRejectsUnkeyedReplacement(t *testing.T) {
	for _, reserve := range []bool{false, true} {
		ctx, home, source := t.Context(), workspaceTemp(t), workspaceRemote(t, "main")
		in := WorktreeCreateParams{Cwd: source, Branch: "stage", Path: filepath.Join(home, "checkout"), ForAgent: true, WorkspaceKey: "first"}
		node := func() *Service { return New(&State{}, home, home, nil, false, linkedHomeHost{}) }
		stop := errors.New("interrupted before creation")
		_, err := node().CreateWorktreeOnce(ctx, in, reserve, func() (proto.WorktreeCreateResult, error) {
			return proto.WorktreeCreateResult{}, stop
		})
		if !errors.Is(err, stop) {
			t.Fatal(err)
		}
		repo, err := RepoAt(ctx, source)
		if err != nil {
			t.Fatal(err)
		}
		manual := WorktreeCreateParams{WorkspaceID: "source", Branch: in.Branch, Path: in.Path}
		result, err := node().CreateFixedWorktree(ctx, &retryWorkspaceHost{calls: 1}, "source", repo, manual)
		if err != nil || result.Path != in.Path || result.WorkspaceID != "opened" {
			t.Fatalf("manual checkout: %+v, %v", result, err)
		}
		result, err = node().CreateWorktreeOnce(ctx, in, reserve, func() (proto.WorktreeCreateResult, error) {
			t.Fatal("existing checkout should not be replaced")
			return proto.WorktreeCreateResult{}, nil
		})
		var refusal *rpc.Error
		if result.Path != "" || !errors.As(err, &refusal) || refusal.Code != proto.CodeWorktreePathTaken {
			t.Fatalf("reserve=%v: adopted the manual checkout: %+v, %v", reserve, result, err)
		}
	}
}

func TestAgentWorktreeReceiptRejectsCaseAliasReplacement(t *testing.T) {
	testCheckoutAliasReplacement(t, "Checkout", "checkout")
}

func TestAgentWorktreeReceiptRejectsUnicodeAliasReplacement(t *testing.T) {
	t.Run("normalization", func(t *testing.T) { testCheckoutAliasReplacement(t, "caf\u00e9", "cafe\u0301") })
	t.Run("full-fold", func(t *testing.T) { testCheckoutAliasReplacement(t, "name\u00df", "namess") })
	t.Run("final-sigma", func(t *testing.T) { testCheckoutAliasReplacement(t, "name\u03c2", "name\u03c3") })
}

func testCheckoutAliasReplacement(t *testing.T, spelling, alternate string) {
	for _, mode := range []string{"keyed", "unkeyed"} {
		t.Run(mode, func(t *testing.T) {
			home, source := workspaceTemp(t), workspaceRemote(t, "main")
			in := WorktreeCreateParams{Cwd: source, Branch: "stage", Path: filepath.Join(home, spelling), ForAgent: true, WorkspaceKey: "first"}
			call := func(req WorktreeCreateParams, create checkoutStep) (proto.WorktreeCreateResult, error) {
				n := New(&State{}, home, home, nil, false, testHost{})
				return n.CreateWorktreeOnce(t.Context(), req, true, create)
			}
			stop := errors.New("interrupted after reservation")
			_, err := call(in, func() (proto.WorktreeCreateResult, error) { return proto.WorktreeCreateResult{}, stop })
			if !errors.Is(err, stop) {
				t.Fatal(err)
			}
			other := in
			other.Path, other.WorkspaceKey = filepath.Join(home, alternate), "second"
			if mode == "unkeyed" {
				other.WorkspaceKey = ""
			}
			if checkoutAlias(in.Path) != checkoutAlias(other.Path) {
				t.Fatal("before creation, both spellings must take the same lock")
			}
			original, err := os.Stat(in.Path)
			if err != nil {
				t.Fatal(err)
			}
			alias, err := os.Stat(other.Path)
			if errors.Is(err, os.ErrNotExist) {
				t.Skip("temporary volume treats these as different directories")
			}
			if err != nil || !os.SameFile(original, alias) {
				t.Fatalf("alias did not resolve to the reserved inode: %v", err)
			}
			creates := 0
			result, err := call(other, func() (proto.WorktreeCreateResult, error) {
				creates++
				workspaceGit(t, source, "worktree", "add", "-b", other.Branch, "--", other.Path)
				return proto.WorktreeCreateResult{Path: other.Path, Branch: other.Branch, WorkspaceID: "second"}, nil
			})
			if err != nil || result.WorkspaceID != "second" {
				t.Fatalf("alias creation: %+v, %v", result, err)
			}
			repeat := func() (proto.WorktreeCreateResult, error) {
				t.Fatal("repeated physical creation")
				return proto.WorktreeCreateResult{}, nil
			}
			got, err := call(in, repeat)
			var conflict *rpc.Error
			if got.Path != "" || !errors.As(err, &conflict) || conflict.Code != proto.CodeWorktreePathTaken || creates != 1 {
				t.Fatalf("first key adopted alias checkout: %+v, err=%v, creates=%d", got, err, creates)
			}
			if mode == "keyed" {
				if replay, err := call(other, repeat); err != nil || replay != result {
					t.Fatalf("creator lost receipt: %+v, %v", replay, err)
				}
			}
		})
	}
}
