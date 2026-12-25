package local

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func linkedHomeFixture(t *testing.T) (svc *Service, home, real, repo string) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "Sample Dev")
	t.Setenv("GIT_AUTHOR_EMAIL", "dev@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Sample Dev")
	t.Setenv("GIT_COMMITTER_EMAIL", "dev@example.com")
	real = resolved(t, t.TempDir())
	home = filepath.Join(resolved(t, t.TempDir()), "home")
	if err := os.Symlink(real, home); err != nil {
		t.Fatal(err)
	}
	repo = mkdir(t, filepath.Join(home, "proj"))
	runPullGit(t, repo, "init", "--initial-branch=main")
	if err := os.WriteFile(filepath.Join(repo, "app.txt"), []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runPullGit(t, repo, "add", "app.txt")
	runPullGit(t, repo, "commit", "-m", "first")
	svc = New(new(State), home, filepath.Join(home, ".persona"), nil, false, linkedHomeHost{home: home, real: real})
	return svc, home, real, repo
}

// gitLinks are the two links of the linked worktree at dest: its .git file's gitdir, and the one back from the
// repository's admin folder.
func gitLinks(t *testing.T, dest string) (forward, back string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dest, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	forward = strings.TrimSpace(strings.TrimPrefix(string(b), "gitdir: "))
	admin := forward
	if !filepath.IsAbs(admin) {
		admin = filepath.Join(dest, admin)
	}
	b, err = os.ReadFile(filepath.Join(admin, "gitdir"))
	if err != nil {
		t.Fatal(err)
	}
	return forward, strings.TrimSpace(string(b))
}

func assertHomeLinks(t *testing.T, home, real, repo, dest string) {
	t.Helper()
	forward, back := gitLinks(t, dest)
	for _, l := range []string{forward, back} {
		if !strings.HasPrefix(l, home+string(filepath.Separator)) || strings.HasPrefix(l, real+string(filepath.Separator)) {
			t.Errorf("link %q of %s is not spelled through the home %s (resolved %s)", l, dest, home, real)
		}
	}
	if back != filepath.Join(dest, ".git") {
		t.Errorf("repository's link back = %q, want %q", back, filepath.Join(dest, ".git"))
	}
	runPullGit(t, dest, "status", "--porcelain")
	if list := runPullGit(t, repo, "worktree", "list", "--porcelain"); strings.Contains(list, "prunable") {
		t.Errorf("the worktree reads as prunable:\n%s", list)
	}
}

func realSpelledLinks(t *testing.T, real, dest string) bool {
	t.Helper()
	forward, back := gitLinks(t, dest)
	return strings.HasPrefix(forward, real+string(filepath.Separator)) && strings.HasPrefix(back, real+string(filepath.Separator))
}

// On a home that is no link the links stay byte for byte as git wrote them.
func TestPortableWorktreeLinksNoopWithoutLinkedHome(t *testing.T) {
	repo := portRepo(t)
	home := resolved(t, filepath.Dir(repo))
	svc := testService(&Service{home: home, dir: filepath.Join(home, ".persona")})
	dest := filepath.Join(home, "trees", "plain")
	runPullGit(t, repo, "worktree", "add", "-b", "plain", "--", dest)
	forward, back := gitLinks(t, dest)
	svc.PortableWorktreeLinks(dest)
	if f, b := gitLinks(t, dest); f != forward || b != back {
		t.Fatalf("links changed on a plain home: %q %q, were %q %q", f, b, forward, back)
	}
}

// Relative links (git 2.48's worktree.useRelativePaths, written here by hand so any git runs the test) are left alone.
func TestPortableWorktreeLinksLeavesRelativeLinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinked home test is unix-only")
	}
	svc, home, _, repo := linkedHomeFixture(t)
	dest := filepath.Join(home, "trees", "rel")
	runPullGit(t, repo, "worktree", "add", "-b", "rel", "--", dest)
	forward, _ := gitLinks(t, dest)
	admin := filepath.Join(repo, ".git", "worktrees", filepath.Base(forward))
	relForward, err := filepath.Rel(dest, admin)
	if err != nil {
		t.Fatal(err)
	}
	relBack, err := filepath.Rel(admin, filepath.Join(dest, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dest, ".git"), []byte("gitdir: "+relForward+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(admin, "gitdir"), []byte(relBack+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	svc.PortableWorktreeLinks(dest)
	if f, b := gitLinks(t, dest); f != relForward || b != relBack {
		t.Fatalf("relative links changed: %q %q", f, b)
	}
}

// A repository outside the home keeps git's links: the home's spelling names nothing there.
func TestPortableWorktreeLinksIgnoresPathsOutsideHome(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinked home test is unix-only")
	}
	outside := portRepo(t)
	svc, _, _, _ := linkedHomeFixture(t)
	dest := filepath.Join(t.TempDir(), "outside-tree")
	runPullGit(t, outside, "worktree", "add", "-b", "outside", "--", dest)
	forward, back := gitLinks(t, dest)
	svc.PortableWorktreeLinks(dest)
	if f, b := gitLinks(t, dest); f != forward || b != back {
		t.Fatalf("links outside the home changed: %q %q, were %q %q", f, b, forward, back)
	}
}

// On Windows the links stay as Git for Windows wrote them, forward slashes and all.
func TestPortableWorktreeLinksLeavesWindowsAlone(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinked home test is unix-only")
	}
	svc, _, real, _ := linkedHomeFixture(t)
	old := worktreeLinksGOOS
	worktreeLinksGOOS = "windows"
	t.Cleanup(func() { worktreeLinksGOOS = old })
	dest := filepath.Join(real, "trees", "win")
	runPullGit(t, filepath.Join(real, "proj"), "worktree", "add", "-b", "win", "--", dest)
	forward, back := gitLinks(t, dest)
	svc.PortableWorktreeLinks(dest)
	if f, b := gitLinks(t, dest); f != forward || b != back {
		t.Fatalf("links rewritten on Windows: %q %q, were %q %q", f, b, forward, back)
	}
}

// A checkout path that holds something is refused with code worktree_path_taken and its path, in the request's
// language; the node still never adopts or overwrites it.
func TestCheckoutPathTakenIsCoded(t *testing.T) {
	repo := portRepo(t)
	home := filepath.Dir(repo)
	svc := testService(&Service{home: home, dir: filepath.Join(home, ".persona")})
	dest := mkdir(t, filepath.Join(home, "taken"))
	if err := os.WriteFile(filepath.Join(dest, "keep.txt"), []byte("mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ locale, words string }{{"", "不是空目录"}, {"en", "already exists and is not empty"}} {
		ctx := i18n.With(t.Context(), i18n.Resolve(c.locale))
		_, err := svc.CheckoutPath(ctx, repo, dest)
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != proto.CodeWorktreePathTaken || !strings.Contains(re.Message, c.words) ||
			!strings.Contains(re.Message, dest) || !strings.Contains(string(re.Data), dest) {
			t.Fatalf("locale %q: refusal = %v", c.locale, err)
		}
	}
	if b, err := os.ReadFile(filepath.Join(dest, "keep.txt")); err != nil || string(b) != "mine\n" {
		t.Fatalf("the folder changed: %q %v", b, err)
	}
}

type linkedPrepareHost struct {
	linkedHomeHost
}

func (linkedPrepareHost) Refresh(context.Context) error { return nil }
func (linkedPrepareHost) CheckoutOwner(string) string   { return "" }

// A leftover of the to-do's branch that git made before (links under the resolved home) and that the node refuses as
// dirty: the refusal names it for a workspace {existing}, so its links are made portable before the refusal, or an
// Agent's terminal there would find no repository.
func TestWorktreePrepareBranchRefusalMakesLinksPortable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinked home test is unix-only")
	}
	svc, home, real, repo := linkedHomeFixture(t)
	svc.host = linkedPrepareHost{linkedHomeHost{home: home, real: real}}
	at := filepath.Join(real, "left", "task-todo-x")
	runPullGit(t, filepath.Join(real, "proj"), "worktree", "add", "-b", "task/todo_x", "--", at)
	if !realSpelledLinks(t, real, at) {
		t.Fatal("fixture: git should have written the resolved home's spelling")
	}
	if err := os.WriteFile(filepath.Join(at, "untracked.txt"), []byte("keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	prep := proto.WorktreePrepare{Root: repo, RepoName: "proj", Branch: "main", Path: svc.CheckoutsDir(nil, "proj")}
	_, err := svc.PrepareBranch(t.Context(), prep, "task/todo_x", false)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != proto.CodeCheckoutDirty {
		t.Fatalf("dirty leftover = %v, want %s", err, proto.CodeCheckoutDirty)
	}
	assertHomeLinks(t, home, real, repo, filepath.Join(home, "left", "task-todo-x"))
}
