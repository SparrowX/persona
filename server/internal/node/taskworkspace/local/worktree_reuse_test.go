package local

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type reuseTestHost struct {
	testHost
	owner      string
	refreshErr error
}

func (h reuseTestHost) Refresh(context.Context) error { return h.refreshErr }
func (h reuseTestHost) CheckoutOwner(string) string   { return h.owner }

func newReuseFixture(t *testing.T) (*Service, string, string, proto.WorktreePrepare) {
	t.Helper()
	repo := resolved(t, portRepo(t))
	home := filepath.Dir(repo)
	svc := New(new(State), home, filepath.Join(home, ".persona"), nil, false, reuseTestHost{})
	prep := proto.WorktreePrepare{Root: repo, RepoName: "proj", Branch: "main", Path: svc.CheckoutsDir(nil, "proj")}
	return svc, home, repo, prep
}

func TestWorktreePrepareTaskCheckoutWithDrafts(t *testing.T) {
	svc, _, repo, prep := newReuseFixture(t)
	at := filepath.Join(mkdir(t, prep.Path), "task-todo_example")
	runPullGit(t, repo, "worktree", "add", "-b", "task/todo_example", "--", at)
	write := func(name, contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(at, name), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("draft.txt", "keep this draft\n")
	got, err := svc.PrepareBranch(t.Context(), prep, "task/todo_example", true)
	if err != nil {
		t.Fatalf("untracked draft blocked reuse: %v", err)
	}
	if got.Existing == nil || got.Existing.Path != at || !got.Existing.InCheckouts {
		t.Fatalf("did not reuse original checkout: %+v", got)
	}
	if data, err := os.ReadFile(filepath.Join(at, "draft.txt")); err != nil || string(data) != "keep this draft\n" {
		t.Fatalf("draft was changed: %q %v", data, err)
	}

	write("app.txt", "tracked edit\n")
	for _, name := range []string{"a staged.txt", "b-staged.txt", "z-staged.txt"} {
		write(name, "staged edit\n")
		runPullGit(t, at, "add", "--", name)
	}
	_, err = svc.PrepareBranch(t.Context(), prep, "task/todo_example", true)
	var refused *rpc.Error
	if !errors.As(err, &refused) || refused.Code != proto.CodeCheckoutDirty {
		t.Fatalf("tracked and staged changes should block reuse: %v", err)
	}
	var fields map[string]string
	if err := json.Unmarshal(refused.Data, &fields); err != nil {
		t.Fatal(err)
	}
	if got := fields["files"]; got != `"a staged.txt", "app.txt", "b-staged.txt"` {
		t.Fatalf("expected at most three changed paths: %q", got)
	}
	if data, err := os.ReadFile(filepath.Join(at, "app.txt")); err != nil || string(data) != "tracked edit\n" {
		t.Fatalf("tracked edit was changed: %q %v", data, err)
	}
}

func TestWorktreePrepareFindsCheckedOutBranch(t *testing.T) {
	svc, home, repo, prep := newReuseFixture(t)
	at := filepath.Join(home, "retained")
	runPullGit(t, repo, "worktree", "add", "-b", "fix/reuse", "--", at)
	ctx := i18n.With(t.Context(), i18n.Resolve("en"))
	got, err := svc.PrepareBranch(ctx, prep, "fix/reuse", false)
	if err != nil {
		t.Fatal(err)
	}
	if got.Existing == nil || got.Existing.Path != at || got.Existing.Branch != "fix/reuse" {
		t.Fatalf("actual checkout was not found: %+v", got)
	}
	if err := os.WriteFile(filepath.Join(at, "untracked.txt"), []byte("keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = svc.PrepareBranch(ctx, prep, "fix/reuse", false)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != proto.CodeCheckoutDirty || !strings.Contains(re.Message, "uncommitted changes") || !strings.Contains(err.Error(), at) {
		t.Fatalf("dirty checkout must refuse with coded error and path: %v", err)
	}
	var data map[string]string
	if json.Unmarshal(re.Data, &data) != nil || data["path"] != at || data["branch"] != "fix/reuse" {
		t.Fatalf("refusal data = %s", re.Data)
	}
	if _, err := os.Stat(filepath.Join(at, "untracked.txt")); err != nil {
		t.Fatal("inspection changed the existing checkout:", err)
	}
}

func TestWorktreePrepareBranchRefusesOwnerAndRefreshFailure(t *testing.T) {
	svc, home, repo, prep := newReuseFixture(t)
	at := filepath.Join(home, "retained")
	runPullGit(t, repo, "worktree", "add", "-b", "fix/reuse", "--", at)
	ctx := i18n.With(t.Context(), i18n.Resolve("en"))

	svc.host = reuseTestHost{owner: "writer-session"}
	_, err := svc.PrepareBranch(ctx, prep, "fix/reuse", false)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != proto.CodeCheckoutInUse || !strings.Contains(err.Error(), at) || !strings.Contains(err.Error(), "writer-session") {
		t.Fatalf("owner refusal = %v", err)
	}

	svc.host = reuseTestHost{refreshErr: errors.New("inventory incomplete")}
	_, err = svc.PrepareBranch(ctx, prep, "fix/reuse", false)
	if !errors.As(err, &re) || re.Code != proto.CodeCheckoutUnverified || !strings.Contains(err.Error(), at) {
		t.Fatalf("refresh failure refusal = %v", err)
	}
}
