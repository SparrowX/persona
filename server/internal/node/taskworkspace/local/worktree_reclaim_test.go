package local

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type worktreeReclaimTestHost struct {
	testHost
	svc         *Service
	agentCwd    string
	processBusy func(context.Context, string) (bool, error)
}

func (h *worktreeReclaimTestHost) AgentRunningIn(dir string) (string, string, bool) {
	if h.agentCwd != "" && Within(realPath(filepath.Clean(h.agentCwd)), realPath(filepath.Clean(dir))) {
		return "live", h.agentCwd, true
	}
	return "", "", false
}

func (h *worktreeReclaimTestHost) ProcessBusy(ctx context.Context, dir string) (bool, error) {
	if h.processBusy != nil {
		return h.processBusy(ctx, dir)
	}
	return false, nil
}

func (h *worktreeReclaimTestHost) LocalStatus(ctx context.Context, dir string) (proto.WorktreeStatus, error) {
	var st proto.WorktreeStatus
	p := proto.ExpandHome(strings.TrimSpace(dir), h.svc.home)
	if p == "" || !filepath.IsAbs(p) {
		return st, nil
	}
	repo, err := RepoAt(ctx, p)
	if err != nil {
		return st, nil
	}
	st.Path, st.Branch = repo.Root(), repo.Branch()
	st.Checkouts = h.svc.CheckoutsDir(nil, repo.Name())
	gitDir, err1 := AbsGit(ctx, st.Path, "--git-dir")
	common, err2 := AbsGit(ctx, st.Path, "--git-common-dir")
	if err1 != nil || err2 != nil || gitDir == common {
		return st, nil
	}
	st.Worktree = true
	st.Ours = Within(realPath(st.Path), realPath(st.Checkouts))
	ReadStatus(ctx, &st, true)
	return st, nil
}

func (h *worktreeReclaimTestHost) RemoveWorktree(ctx context.Context, path string) (proto.WorktreeRemoved, error) {
	st, err := h.LocalStatus(ctx, path)
	if err != nil {
		return proto.WorktreeRemoved{}, err
	}
	return h.svc.RemoveCheckout(ctx, st, false, false, nil)
}

type worktreeReclaimFixture struct {
	svc  *Service
	host *worktreeReclaimTestHost
	home string
	repo string
}

// reclaimFixture is a local worktree service whose repository has a pushed main branch (origin, a bare repository),
// with no process found in any folder unless a test says otherwise.
func reclaimFixture(t *testing.T) worktreeReclaimFixture {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "Sample Dev")
	t.Setenv("GIT_AUTHOR_EMAIL", "dev@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Sample Dev")
	t.Setenv("GIT_COMMITTER_EMAIL", "dev@example.com")
	home := resolved(t, t.TempDir())
	repo := mkdir(t, filepath.Join(home, "proj"))
	runPullGit(t, repo, "init", "--initial-branch=main")
	if err := os.WriteFile(filepath.Join(repo, "app.txt"), []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runPullGit(t, repo, "add", "app.txt")
	runPullGit(t, repo, "commit", "-m", "first")
	origin := filepath.Join(t.TempDir(), "origin.git")
	runPullGit(t, repo, "init", "--bare", origin)
	runPullGit(t, repo, "remote", "add", "origin", origin)
	runPullGit(t, repo, "push", "-q", "origin", "main")
	h := &worktreeReclaimTestHost{}
	svc := New(new(State), home, filepath.Join(home, ".persona"), nil, false, h)
	h.svc = svc
	return worktreeReclaimFixture{svc: svc, host: h, home: home, repo: repo}
}

// taskWorktree makes the closed task todo's own worktree (task/<todo>) the way a task's new workspace has it.
func taskWorktree(t *testing.T, w worktreeReclaimFixture, todo string) proto.WorktreeAdded {
	t.Helper()
	repo, err := RepoAt(context.Background(), w.repo)
	if err != nil {
		t.Fatal(err)
	}
	a, err := w.svc.AddAgentWorktree(context.Background(), nil, repo, "task/"+todo, "")
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func gitListsWorktree(t *testing.T, repo, path string) bool {
	t.Helper()
	out := runPullGit(t, repo, "worktree", "list", "--porcelain")
	return strings.Contains(out, "worktree "+resolved(t, filepath.Dir(path))+string(filepath.Separator)+filepath.Base(path)) ||
		strings.Contains(out, "worktree "+path)
}

func reclaimRefusalCode(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

// Nothing to lose: the worktree goes, its branch stays, and git forgets worktrees whose folders are gone (prune).
func TestWorktreeReclaimRemovesCleanPushedWorktree(t *testing.T) {
	w := reclaimFixture(t)
	ctx := context.Background()
	a := taskWorktree(t, w, "todo_a")
	stale := taskWorktree(t, w, "todo_stale")
	if err := os.RemoveAll(stale.Path); err != nil {
		t.Fatal(err)
	}
	res, err := w.svc.WorktreeReclaim(ctx, a.Path, "task/todo_a")
	if err != nil || !res.Removed || res.Branch != "task/todo_a" {
		t.Fatalf("reclaim: %+v %v", res, err)
	}
	if _, err := os.Stat(a.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the folder is still there: %v", err)
	}
	if !BranchExists(ctx, w.repo, "task/todo_a") {
		t.Fatal("the branch went with the worktree")
	}
	if gitListsWorktree(t, w.repo, a.Path) || gitListsWorktree(t, w.repo, stale.Path) {
		t.Fatalf("git still lists them:\n%s", runPullGit(t, w.repo, "worktree", "list", "--porcelain"))
	}
}

// Every guard keeps the worktree, with its own code.
func TestWorktreeReclaimGuards(t *testing.T) {
	type guard struct {
		name   string
		branch string // "" is the worktree's own
		path   func(a proto.WorktreeAdded) string
		setup  func(t *testing.T, w worktreeReclaimFixture, a proto.WorktreeAdded)
		code   string
	}
	write := func(rel, body string) func(*testing.T, worktreeReclaimFixture, proto.WorktreeAdded) {
		return func(t *testing.T, _ worktreeReclaimFixture, a proto.WorktreeAdded) {
			if err := os.WriteFile(filepath.Join(a.Path, rel), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	gitDirFile := func(name string) func(*testing.T, worktreeReclaimFixture, proto.WorktreeAdded) {
		return func(t *testing.T, _ worktreeReclaimFixture, a proto.WorktreeAdded) {
			dir := strings.TrimSpace(runPullGit(t, a.Path, "rev-parse", "--absolute-git-dir"))
			if err := os.WriteFile(filepath.Join(dir, name), []byte("0000000000000000000000000000000000000000\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, g := range []guard{
		{name: "modified", setup: write("app.txt", "changed\n"), code: reclaimDirty},
		{name: "untracked", setup: write("notes.txt", "mine\n"), code: reclaimDirty},
		{name: "ignored", setup: func(t *testing.T, w worktreeReclaimFixture, a proto.WorktreeAdded) {
			if err := os.WriteFile(filepath.Join(w.repo, ".git", "info", "exclude"), []byte(".env\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			write(".env", "local configuration\n")(t, w, a)
		}, code: reclaimDirty},
		{name: "staged", setup: func(t *testing.T, w worktreeReclaimFixture, a proto.WorktreeAdded) {
			write("new.txt", "x\n")(t, w, a)
			runPullGit(t, a.Path, "add", "new.txt")
		}, code: reclaimDirty},
		{name: "merge under way", setup: gitDirFile("MERGE_HEAD"), code: reclaimOperation},
		{name: "cherry-pick under way", setup: gitDirFile("CHERRY_PICK_HEAD"), code: reclaimOperation},
		{name: "bisect under way", setup: gitDirFile("BISECT_LOG"), code: reclaimOperation},
		{name: "locked", setup: func(t *testing.T, w worktreeReclaimFixture, a proto.WorktreeAdded) {
			runPullGit(t, w.repo, "worktree", "lock", "--reason", "keep", a.Path)
		}, code: reclaimLocked},
		{name: "unpushed commit", setup: func(t *testing.T, w worktreeReclaimFixture, a proto.WorktreeAdded) {
			write("app.txt", "two\n")(t, w, a)
			runPullGit(t, a.Path, "commit", "-qam", "local only")
		}, code: reclaimUnpushed},
		{name: "no remote", setup: func(t *testing.T, w worktreeReclaimFixture, a proto.WorktreeAdded) {
			runPullGit(t, w.repo, "remote", "remove", "origin")
		}, code: reclaimUnpushed},
		{name: "agent running", setup: func(t *testing.T, w worktreeReclaimFixture, a proto.WorktreeAdded) {
			w.host.agentCwd = filepath.Join(a.Path, "sub")
		}, code: reclaimInUse},
		{name: "process inside", setup: func(t *testing.T, w worktreeReclaimFixture, a proto.WorktreeAdded) {
			w.host.processBusy = func(_ context.Context, dir string) (bool, error) { return realPath(dir) == realPath(a.Path), nil }
		}, code: reclaimBusyProcess},
		{name: "process listing fails", setup: func(t *testing.T, w worktreeReclaimFixture, _ proto.WorktreeAdded) {
			w.host.processBusy = func(context.Context, string) (bool, error) { return false, errors.New("no lsof") }
		}, code: reclaimBusyProcess},
		{name: "another task's branch", branch: "task/todo_other", code: reclaimBranch},
		{name: "not a task branch", branch: "persona/agent", code: reclaimBranch},
		{name: "no branch", branch: "task/", code: reclaimBranch},
		{name: "a folder inside it", path: func(a proto.WorktreeAdded) string { return filepath.Join(a.Path, "sub") },
			setup: func(t *testing.T, _ worktreeReclaimFixture, a proto.WorktreeAdded) {
				if err := os.MkdirAll(filepath.Join(a.Path, "sub"), 0o755); err != nil {
					t.Fatal(err)
				}
			}, code: reclaimNotOurs},
		{name: "relative path", path: func(proto.WorktreeAdded) string { return "proj" }, code: reclaimNotOurs},
	} {
		t.Run(g.name, func(t *testing.T) {
			w := reclaimFixture(t)
			a := taskWorktree(t, w, "todo_a")
			if g.setup != nil {
				g.setup(t, w, a)
			}
			branch, path := "task/todo_a", a.Path
			if g.branch != "" {
				branch = g.branch
			}
			if g.path != nil {
				path = g.path(a)
			}
			res, err := w.svc.WorktreeReclaim(context.Background(), path, branch)
			if reclaimRefusalCode(err) != g.code || res.Removed {
				t.Fatalf("reclaim: %+v %v, want %s", res, err, g.code)
			}
			if _, err := os.Stat(a.Path); err != nil {
				t.Fatalf("the worktree went: %v", err)
			}
		})
	}
}

// Folders that are not one of the task's worktrees: the main checkout, a worktree made outside the node's checkouts
// folder, and a plain folder.
func TestWorktreeReclaimOnlyPersonasWorktrees(t *testing.T) {
	w := reclaimFixture(t)
	ctx := context.Background()
	runPullGit(t, w.repo, "branch", "task/todo_main")
	elsewhere := filepath.Join(t.TempDir(), "mine")
	runPullGit(t, w.repo, "worktree", "add", "-q", "-b", "task/todo_mine", elsewhere)
	for name, c := range map[string][2]string{
		"main checkout":   {w.repo, "task/todo_main"},
		"user's worktree": {elsewhere, "task/todo_mine"},
		"plain folder":    {t.TempDir(), "task/todo_x"},
	} {
		if res, err := w.svc.WorktreeReclaim(ctx, c[0], c[1]); reclaimRefusalCode(err) != reclaimNotOurs || res.Removed {
			t.Errorf("%s: %+v %v", name, res, err)
		}
	}
	if _, err := os.Stat(elsewhere); err != nil {
		t.Fatalf("the user's worktree went: %v", err)
	}
}

func TestParseLsofCwds(t *testing.T) {
	out := []byte("p1\nfcwd\nn/\np42\nfcwd\nn/Users/me/wt\np7\nfcwd\nn/tmp/x y\n")
	got := parseLsofCwds(out, 42)
	if strings.Join(got, "|") != "/|/tmp/x y" {
		t.Fatalf("parsed %q", got)
	}
}

// The real process lookup sees a process whose working directory is inside the folder, and none in another one.
func TestProcessCwdInsideFindsAProcess(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		if _, err := ProcessCwdInside(context.Background(), t.TempDir()); err == nil {
			t.Fatal("no process listing here, yet no error")
		}
		return
	}
	if runtime.GOOS == "darwin" {
		if _, err := exec.LookPath("lsof"); err != nil {
			t.Skip("no lsof")
		}
	}
	busy := t.TempDir()
	sub := filepath.Join(busy, "sub")
	if err := os.Mkdir(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sleep", "30")
	cmd.Dir = sub
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if in, err := ProcessCwdInside(ctx, busy); err != nil || !in {
		t.Fatalf("a process in %s: %v %v", sub, in, err)
	}
	// Other same-user processes can be opaque on a locked-down host.
	if in, err := ProcessCwdInside(ctx, t.TempDir()); in {
		t.Fatalf("an empty folder: %v %v", in, err)
	}
}
