package traex

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeOwnerFile(t *testing.T, home, thread string, pid int, processName string, mtime time.Time) {
	t.Helper()
	dir := filepath.Join(home, "thread-writer-locks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(map[string]any{"pid": pid, "process_name": processName})
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, thread+".owner.json")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if !mtime.IsZero() {
		if err := os.Chtimes(p, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTraexOwners(t *testing.T) {
	home := t.TempDir()
	const alivePID = 4201
	const deadPID = 1 << 30
	writeOwnerFile(t, home, "0f000000-0000-4000-8000-0000000000a1", alivePID, "TRAE CLI", time.Now())
	writeOwnerFile(t, home, "0f000000-0000-4000-8000-0000000000a2", deadPID, "TRAE CLI", time.Now())

	set := ReadOwners(OwnerDeps{
		Home:        home,
		Alive:       func(pid int) bool { return pid == alivePID },
		ProcessArgv: func(int) ([]string, error) { return []string{"traex"}, nil },
		RolloutPath: func(string, string) string { return "" },
		MetaOf:      func(string, string) Meta { return Meta{} },
	}, nil)
	if len(set.Direct) != 1 || len(set.Direct[alivePID]) != 1 || set.Direct[alivePID][0] != "0f000000-0000-4000-8000-0000000000a1" {
		t.Fatalf("owners = %v", set.Direct)
	}
}

// The guardian that reviews the compatible CLI's tool calls writes a thread of its own from the same process, with a newer owner
// file than the conversation's; the pane runs the conversation (2026-11-01: the app showed the review).
func TestTraexOwnersPickTheConversation(t *testing.T) {
	now := time.Now()
	const pid = 4202
	rollouts := map[string]Meta{
		testThreadMain:     {Root: testThreadMain, Cwd: "/work/app", Sub: false},
		testThreadGuardian: {Root: testThreadMain, Cwd: "/work/app", Sub: true},
		testThreadOld:      {Root: testThreadOld, Cwd: "/work/app", Sub: false},
		testThreadNew:      {Root: testThreadNew, Cwd: "/work/app", Sub: false},
	}
	readNewest := func(t *testing.T, owners ...string) string {
		t.Helper()
		home := t.TempDir()
		for i, o := range owners {
			writeOwnerFile(t, home, o, pid, "TRAE CLI", now.Add(time.Duration(i-len(owners))*time.Minute))
		}
		set := ReadOwners(OwnerDeps{
			Home:        home,
			Alive:       func(p int) bool { return p == pid },
			ProcessArgv: func(int) ([]string, error) { return []string{"traex"}, nil },
			RolloutPath: func(_, id string) string {
				if _, ok := rollouts[id]; ok {
					return "/rollout/" + id
				}
				return ""
			},
			MetaOf: func(_, path string) Meta {
				return rollouts[filepath.Base(path)]
			},
		}, nil)
		if ids := set.Direct[pid]; len(ids) > 0 {
			return ids[0]
		}
		return ""
	}
	if got := readNewest(t, testThreadMain, testThreadGuardian); got != testThreadMain {
		t.Fatalf("conversation and guardian: got %s", got)
	}
	if got := readNewest(t, testThreadGuardian); got != testThreadMain {
		t.Fatalf("only the guardian's owner file: got %s, want its conversation", got)
	}

	// Compatible CLI versions whose session_meta says nothing about subagents: the newest thread, as before.
	if got := readNewest(t, testThreadOld, testThreadNew); got != testThreadNew {
		t.Fatalf("legacy threads: got %s", got)
	}
}

func TestTraexPaneOwnersWaitForPaginatedMetadata(t *testing.T) {
	home := t.TempDir()
	const pid = 4203
	writeOwnerFile(t, home, testThreadNew, pid, "TRAE CLI", time.Now())
	threads := map[string]Thread{
		testThreadMain:     {ID: testThreadMain, Source: "cli", Cwd: "/work/app"},
		testThreadGuardian: {ID: testThreadGuardian, Source: `{"subagent":{"other":"guardian"}}`, Cwd: "/work/app"},
	}
	set := ReadOwners(OwnerDeps{
		Home:        home,
		Alive:       func(p int) bool { return p == pid },
		ProcessArgv: func(int) ([]string, error) { return []string{"traex"}, nil },
		RolloutPath: func(string, string) string { return "" },
		MetaOf:      func(string, string) Meta { return Meta{} },
		Paginated:   true,
	}, threads)
	if len(set.Direct) != 0 {
		t.Fatalf("an owner absent from paginated metadata was guessed to be a conversation: %v", set.Direct)
	}
}

func TestReadOwnersClassifiesSharedWriters(t *testing.T) {
	home := t.TempDir()
	now := time.Now()
	const (
		directPID     = 5001
		sharedNamePID = 5002
		sharedArgvPID = 5003
	)
	writeOwnerFile(t, home, testThreadMain, directPID, "TRAE CLI", now)
	writeOwnerFile(t, home, testThreadOld, sharedNamePID, "traecli app-server", now)
	writeOwnerFile(t, home, testThreadNew, sharedArgvPID, "TRAE CLI", now)
	threads := map[string]Thread{
		testThreadMain: {ID: testThreadMain, Source: "cli", Cwd: "/work/app"},
		testThreadOld:  {ID: testThreadOld, Source: "cli", Cwd: "/work/app"},
		testThreadNew:  {ID: testThreadNew, Source: "cli", Cwd: "/work/app"},
	}
	set := ReadOwners(OwnerDeps{
		Home:  home,
		Alive: func(int) bool { return true },
		ProcessArgv: func(pid int) ([]string, error) {
			if pid == sharedArgvPID {
				return []string{"traecli", "app-server", "--listen", "unix:///tmp/trae.sock"}, nil
			}
			return []string{"traecli"}, nil
		},
		RolloutPath: func(string, string) string { return "" },
		MetaOf:      func(string, string) Meta { return Meta{} },
		Paginated:   true,
	}, threads)

	if got := set.Direct[directPID]; len(got) != 1 || got[0] != testThreadMain {
		t.Fatalf("direct owner = %v, want [%s]", got, testThreadMain)
	}
	if _, ok := set.Direct[sharedNamePID]; ok {
		t.Fatalf("shared-by-name writer leaked into Direct: %v", set.Direct)
	}
	if _, ok := set.Direct[sharedArgvPID]; ok {
		t.Fatalf("shared-by-argv writer leaked into Direct: %v", set.Direct)
	}
	if !set.SharedThreads[testThreadOld] || !set.SharedThreads[testThreadNew] || set.SharedThreads[testThreadMain] {
		t.Fatalf("shared threads = %v", set.SharedThreads)
	}
}
