package local

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestAgentWorktreeReceiptRejectsUnownedCheckout(t *testing.T) {
	ctx := t.Context()
	home, repo := workspaceTemp(t), workspaceRemote(t, "main")
	in := WorktreeCreateParams{Cwd: repo, Branch: "role-task-2", Path: filepath.Join(home, "checkout"), ForAgent: true, WorkspaceKey: "stage"}
	call := func(req WorktreeCreateParams, create func() (proto.WorktreeCreateResult, error)) (proto.WorktreeCreateResult, error) {
		n := New(&State{}, home, home, nil, false, testHost{})
		return n.CreateWorktreeOnce(ctx, req, false, create)
	}
	unexpected := func() (proto.WorktreeCreateResult, error) {
		t.Fatal("unexpected additional worktree creation")
		return proto.WorktreeCreateResult{}, nil
	}
	refuse := func(req WorktreeCreateParams) {
		t.Helper()
		got, err := call(req, unexpected)
		var reply *rpc.Error
		if !errors.As(err, &reply) || reply.Code != proto.CodeWorktreePathTaken || got.Path != "" {
			t.Fatalf("unowned worktree: got %+v, %v", got, err)
		}
	}

	// The same branch, source and destination alone do not confer ownership.
	other := in
	other.Path, other.Branch, other.WorkspaceKey = filepath.Join(home, "unrelated"), "unrelated", "fresh"
	workspaceGit(t, repo, "worktree", "add", "-b", other.Branch, "--", other.Path)
	for range 2 {
		refuse(other)
	}
	if got, err := os.ReadFile(filepath.Join(other.Path, "file.txt")); err != nil || string(got) != "base\n" {
		t.Fatalf("changed unrelated checkout: %q, %v", got, err)
	}

	want := proto.WorktreeCreateResult{Path: in.Path, Branch: in.Branch, WorkspaceID: "space"}
	created, err := call(in, func() (proto.WorktreeCreateResult, error) {
		workspaceGit(t, repo, "worktree", "add", "-b", in.Branch, "--", in.Path)
		return want, nil
	})
	if err != nil || created != want {
		t.Fatalf("create: %+v, %v", created, err)
	}
	replayed, err := call(in, unexpected)
	if err != nil || replayed != want {
		t.Fatalf("lost receipt after node restart: %+v, %v", replayed, err)
	}
	different := in
	different.WorkspaceKey = "another"
	refuse(different)
	different = in
	different.Cwd = workspaceRemote(t, "main")
	refuse(different)
	different = in
	different.Path = filepath.Join(home, "redirect")
	refuse(different)
	workspaceGit(t, in.Path, "checkout", "-b", "different")
	refuse(in)
	workspaceGit(t, in.Path, "checkout", in.Branch)

	// Keeping the Git registration and restoring the exact same branch at
	// the same path is insufficient after directory replacement.
	if err := os.Rename(in.Path, in.Path+"-moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(in.Path, 0700); err != nil {
		t.Fatal(err)
	}
	link, err := os.ReadFile(filepath.Join(in.Path+"-moved", ".git"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(in.Path, ".git"), link, 0600); err != nil {
		t.Fatal(err)
	}
	refuse(in)
}

func TestAgentWorktreeReceiptGuardsReservedDestination(t *testing.T) {
	ctx := t.Context()
	home, repo := workspaceTemp(t), workspaceRemote(t, "main")
	in := WorktreeCreateParams{Cwd: repo, Branch: "role-task", Path: filepath.Join(home, "checkout"), ForAgent: true, WorkspaceKey: "stage"}
	n := New(&State{}, home, home, nil, false, testHost{})
	stop := errors.New("interrupted before worktree add")
	_, err := n.CreateWorktreeOnce(ctx, in, true, func() (proto.WorktreeCreateResult, error) {
		return proto.WorktreeCreateResult{}, stop
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	if err := os.Rename(in.Path, in.Path+"-old"); err != nil {
		t.Fatal(err)
	}
	workspaceGit(t, repo, "worktree", "add", "-b", in.Branch, "--", in.Path)
	_, err = n.CreateWorktreeOnce(ctx, in, true, func() (proto.WorktreeCreateResult, error) {
		t.Fatal("should refuse the replacement before invoking the host")
		return proto.WorktreeCreateResult{}, nil
	})
	var conflict *rpc.Error
	if !errors.As(err, &conflict) || conflict.Code != proto.CodeWorktreePathTaken {
		t.Fatalf("accepted unowned checkout after reservation replacement: %v", err)
	}
}

func TestAgentWorktreeReceiptRequiresFixedPath(t *testing.T) {
	source := workspaceTemp(t)
	fixed := WorktreeCreateParams{Cwd: source, Path: filepath.Join(source, "checkout"), Branch: "stage", ForAgent: true, WorkspaceKey: "key"}
	for _, mode := range []string{"composer", "automatic", "manual"} {
		in := fixed
		in.Composer, in.AutoName, in.ForAgent = mode == "composer", mode == "automatic", mode != "manual"
		if err := in.ValidateWorkspaceKey(); err == nil {
			t.Errorf("accepted keyed %s request", mode)
		}
		in.WorkspaceKey = ""
		if err := in.ValidateWorkspaceKey(); err != nil {
			t.Errorf("legacy %s request: %v", mode, err)
		}
	}
}
