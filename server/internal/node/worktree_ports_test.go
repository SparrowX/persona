//go:build !node_shard || node_extgate

package node

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
)

// A start tab's environment in a linked worktree carries its port block after the usual start variables, while
// the main checkout's environment is unchanged and the typed start line keeps all three variables.
func TestStartShellEnvIncludesWorktreePorts(t *testing.T) {
	ctx := context.Background()
	w := worktreeNode(t)
	one := filepath.Join(w.home, "task-todo_one")
	runPullGit(t, w.repo, "worktree", "add", "-b", "task/todo_one", "--", one)

	nodeDir := t.TempDir()
	start := startShellEnvAt(ctx, nodeDir, one)
	base := startShellEnvFor(nodeDir)
	if !slices.Equal(start[:len(base)], base) || !slices.Equal(start[len(base):], localws.WorktreePortEnv(ctx, one)) {
		t.Fatalf("start env %v", start)
	}
	if got := startShellEnvAt(ctx, nodeDir, w.repo); !slices.Equal(got, base) {
		t.Fatalf("main checkout's start env %v", got)
	}
	// they reach the Agent: the typed start line unsets neither them nor anything of theirs
	for _, name := range append(agentUnsetNames(), startupOnlyEnv...) {
		if name == "PERSONA_PORT" || name == "PERSONA_PORT_RANGE" || name == "PORT" {
			t.Fatalf("%s is unset before the Agent starts", name)
		}
	}
}

// worktree.status reports the block as metadata for a linked worktree on a terminal host, and none for the main
// checkout.
func TestWorktreeStatusReportsPorts(t *testing.T) {
	w := worktreeNode(t)
	ctx := context.Background()
	a, err := w.n.worktreeAdd(ctx, "", w.repo, "", "Port check")
	if err != nil {
		t.Fatal(err)
	}
	st, err := w.n.worktreeStatus(ctx, "", a.Path)
	if err != nil || !st.Worktree {
		t.Fatalf("status %+v %v", st, err)
	}
	want, ok := localws.WorktreePort(ctx, a.Path)
	if !ok || st.Port != want || st.PortRange != localws.WorktreePortRange(want) {
		t.Fatalf("status port %d %q, want %d", st.Port, st.PortRange, want)
	}
	if main, err := w.n.worktreeStatus(ctx, "", w.repo); err != nil || main.Port != 0 || main.PortRange != "" {
		t.Fatalf("main checkout status %+v %v", main, err)
	}
}

// keepCallerGit puts the caller's git first on PATH, alone in a folder of its own, for a test whose fixture
// narrowed PATH to <fake bin>:/usr/bin:/bin (fakeClaudeHomeFiles): the git there can be older than the caller's, as
// a system 2.20 beside a newer one in ~/.local/bin. It skips the test when that git is older than major.minor.
func keepCallerGit(t *testing.T, gitBin string, gitErr error, major, minor int) {
	t.Helper()
	if gitErr != nil {
		t.Skipf("no git on PATH: %v", gitErr)
	}
	out, err := exec.Command(gitBin, "--version").Output()
	if err != nil {
		t.Fatalf("%s --version: %v", gitBin, err)
	}
	var gotMajor, gotMinor int
	if _, err := fmt.Sscanf(string(out), "git version %d.%d", &gotMajor, &gotMinor); err != nil {
		t.Fatalf("%s --version said %q: %v", gitBin, out, err)
	}
	if gotMajor < major || gotMajor == major && gotMinor < minor {
		t.Skipf("%s is git %d.%d; this test needs git %d.%d or newer", gitBin, gotMajor, gotMinor, major, minor)
	}
	dir := t.TempDir()
	if err := os.Symlink(gitBin, filepath.Join(dir, filepath.Base(gitBin))); err != nil {
		t.Skipf("cannot put %s on the test's PATH: %v", gitBin, err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// A start in a linked worktree opens its tab with the ports in the shell's environment (herdr's workspace.create env).
func TestStartTabInWorktreeCarriesPorts(t *testing.T) {
	gitBin, gitErr := exec.LookPath("git")
	useSignedInClaudeProbe(t)
	keepCallerGit(t, gitBin, gitErr, 2, 28) // `git init --initial-branch`
	withPaneShell(t, "/bin/zsh")
	n, f, home := herdrNode(t)
	withStartWaits(n, 200*time.Millisecond, 200*time.Millisecond) // the fake shell never runs claude
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_AUTHOR_NAME", "Sample Dev")
	t.Setenv("GIT_AUTHOR_EMAIL", "dev@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Sample Dev")
	t.Setenv("GIT_COMMITTER_EMAIL", "dev@example.com")
	repo := mkdir(t, filepath.Join(home, "proj"))
	runPullGit(t, repo, "init", "--initial-branch=main")
	if err := os.WriteFile(filepath.Join(repo, "app.txt"), []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runPullGit(t, repo, "add", "app.txt")
	runPullGit(t, repo, "commit", "-m", "first")
	wt := filepath.Join(home, "task-todo_ports")
	runPullGit(t, repo, "worktree", "add", "-b", "task/todo_ports", "--", wt)

	f.reply("workspace.list", map[string]any{"workspaces": []any{}})
	f.reply("workspace.create", map[string]any{"workspace": map[string]any{"workspace_id": "w7"},
		"tab": map[string]any{"tab_id": "w7:t1"}, "root_pane": map[string]any{"pane_id": "w7:p1"}})
	_, _ = request(t, n, "session.start", map[string]any{"cwd": wt, "launcher": "claude"})
	spaces := callsOf(f, "workspace.create")
	if len(spaces) == 0 {
		t.Fatalf("workspace.create %v", f.trace("workspace.create"))
	}
	env := spawnEnvOf(spaces[0])
	want := envMap(localws.WorktreePortEnv(context.Background(), wt))
	if len(want) != 3 {
		t.Fatalf("no ports for the worktree: %v", want)
	}
	for k, v := range want {
		if env[k] != v {
			t.Errorf("workspace.create env %s=%v, want %s (env %v)", k, env[k], v, env)
		}
	}
	if env["PERSONA_AGENT"] != "1" {
		t.Errorf("the Agent mark is missing: %v", env)
	}
}
