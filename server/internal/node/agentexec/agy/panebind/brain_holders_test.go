package panebind_test

import (
	"context"
	"errors"
	"os"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
)

func TestBrainHoldersUsesOneBudgetAndExcludesManagedWorkers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), panebind.ProbeTimeout)
		defer cancel()
		p := panebind.BrainHoldersPorts{
			Agent: "agy", RootPid: 42,
			ListProcs: func(context.Context) (map[int]panebind.Proc, error) {
				return map[int]panebind.Proc{
					7: {Cmd: "agy"}, 8: {Cmd: "agy"}, 9: {Cmd: "agy"},
					10: {Cmd: "agy", PPID: 42}, 11: {Cmd: "agy"}, 12: {Cmd: "other"},
				}, nil
			},
			IsACP: func(pid int) bool { return pid == 11 },
			Alive: func(int) bool { return true },
			OpenFiles: func(ctx context.Context, pid int) ([]string, bool) {
				if pid < 7 || pid > 9 {
					t.Errorf("probed an unrelated process %d", pid)
				}
				select {
				case <-ctx.Done():
					return nil, false
				case <-time.After(panebind.ProbeTimeout * 2 / 5):
					return []string{"/work/brain/" + migPbTestID}, true
				}
			},
		}
		if got, ok := panebind.BrainHolders(ctx, p); !ok || len(got[migPbTestID]) != 3 {
			t.Fatalf("incomplete probe: %v, %v", got, ok)
		}
	})
}

// Migrated from server/internal/node/agybrain_test.go (#41307, W13-4E).
// The agy processes the node started (the companion's agy acp under it) open brain directories as well, and so does an
// external companion's agy acp, which is not under it: only the others count. A process gone while it was read is
// skipped; a live one that cannot be read leaves the whole read unknown.
func TestAgyBrainHolders(t *testing.T) {
	self, live := os.Getpid(), os.Getppid()
	p := panebind.BrainHoldersPorts{
		Agent:   "agy",
		RootPid: self,
		ListProcs: func(context.Context) (map[int]panebind.Proc, error) {
			return map[int]panebind.Proc{
				live: {PPID: 1, Cmd: "agy"},     // a terminal's agy
				200:  {PPID: self, Cmd: "node"}, // the built-in companion
				201:  {PPID: 200, Cmd: "agy"},   // its agy acp
				202:  {PPID: 1, Cmd: "agy"},     // an external companion's agy acp
				300:  {PPID: 1, Cmd: "zsh"},
			}, nil
		},
		IsACP: func(pid int) bool { return pid == 201 || pid == 202 },
		Alive: func(pid int) bool { return pid == live },
		OpenFiles: func(_ context.Context, pid int) ([]string, bool) {
			if pid != live {
				t.Errorf("read the files of pid %d", pid)
			}
			return []string{"/a/brain/" + migPbTestID, "/a/brain/" + migPbOtherTestID + "/x"}, true
		},
	}
	open, ok := panebind.BrainHolders(t.Context(), p)
	if !ok || len(open[migPbTestID]) != 1 || open[migPbTestID][0] != live || len(open[migPbOtherTestID]) != 1 || len(open) != 2 {
		t.Fatalf("open %v ok %v", open, ok)
	}
	p.OpenFiles = func(context.Context, int) ([]string, bool) { return nil, false }
	if _, ok := panebind.BrainHolders(t.Context(), p); ok {
		t.Fatal("a live agy whose files cannot be read read as nothing open")
	}
	p.ListProcs = func(context.Context) (map[int]panebind.Proc, error) {
		return map[int]panebind.Proc{1 << 30: {PPID: 1, Cmd: "agy"}}, nil // gone by the time it is read
	}
	if open, ok := panebind.BrainHolders(t.Context(), p); !ok || len(open) != 0 {
		t.Fatalf("a gone agy: open %v ok %v", open, ok)
	}
}

// Migrated from server/internal/node/agybrain_test.go (#41307, W13-4E).
func TestAgyIsACPRecognizesLeadingGlobalFlags(t *testing.T) {
	cases := []struct {
		name string
		argv []string
		want bool
	}{
		{"plain acp", []string{"/usr/local/bin/agy", "acp"}, true},
		{"inbox settings before acp", []string{"/usr/local/bin/agy", "--settings", "/tmp/policy/settings.json", "acp", "--gemini-dir", "/tmp/policy/gemini", "--include-default-customizations=false"}, true},
		{"single-dash go flag before acp", []string{"agy", "-settings", "/tmp/policy/settings.json", "acp"}, true},
		{"inline settings before acp", []string{"agy", "--settings=/tmp/policy/settings.json", "acp"}, true},
		{"multiple global flags before acp", []string{"agy", "--gemini_dir", "/tmp/g", "--app_data_dir", "/tmp/a", "--log-file", "/tmp/agy.log", "--settings", "/tmp/s.json", "acp"}, true},
		{"double-dash directly before acp", []string{"agy", "--settings", "/tmp/s.json", "--", "acp"}, true},
		{"terminal interactive no args", []string{"agy"}, false},
		{"empty argv", nil, false},
		{"trailing value flag missing value", []string{"agy", "--settings"}, false},
		{"terminal settings value is acp", []string{"agy", "--settings", "acp"}, false},
		{"terminal print prompt is acp", []string{"agy", "-p", "acp"}, false},
		{"terminal continue flag", []string{"agy", "-c"}, false},
		{"double-dash before non-acp arg", []string{"agy", "--", "chat"}, false},
		{"triple-dash malformed flag fails closed", []string{"agy", "---settings", "/tmp/s.json", "acp"}, false},
		{"unknown leading flag fails closed", []string{"agy", "--unknown-flag", "acp"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := panebind.ArgvIsACP(tc.argv); got != tc.want {
				t.Fatalf("ArgvIsACP(%q) = %v, want %v", tc.argv, got, tc.want)
			}
		})
	}
	isACPWith := func(readArgv func(int) ([]string, error)) func(int) bool {
		return func(pid int) bool {
			argv, err := readArgv(pid)
			return err == nil && panebind.ArgvIsACP(argv)
		}
	}
	t.Run("unreadable argv fails closed", func(t *testing.T) {
		isACP := isACPWith(func(int) ([]string, error) { return nil, errors.New("unreadable") })
		if isACP(9999) {
			t.Fatal("isACP returned true on processArgv error")
		}
	})

	// End-to-end through BrainHolders using ArgvIsACP: external Inbox/Guest ACP worker with
	// leading --settings must be skipped, while a terminal agy and an unreadable-argv agy are kept.
	t.Run("agyBrainHolders skips external inbox acp worker end-to-end", func(t *testing.T) {
		live := os.Getppid()
		const inboxACP = 4001
		const unreadPID = 4002
		p := panebind.BrainHoldersPorts{
			Agent:   "agy",
			RootPid: os.Getpid(),
			ListProcs: func(context.Context) (map[int]panebind.Proc, error) {
				return map[int]panebind.Proc{
					live:      {PPID: 1, Cmd: "agy"},
					inboxACP:  {PPID: 1, Cmd: "agy"},
					unreadPID: {PPID: 1, Cmd: "agy"},
				}, nil
			},
			IsACP: isACPWith(func(pid int) ([]string, error) {
				switch pid {
				case inboxACP:
					return []string{"/usr/local/bin/agy", "--settings", "/tmp/policy/settings.json", "acp", "--gemini-dir", "/tmp/policy/gemini"}, nil
				case live:
					return []string{"agy", "--settings", "/tmp/user.json"}, nil
				default:
					return nil, errors.New("EPERM")
				}
			}),
			Alive: func(int) bool { return true },
			OpenFiles: func(_ context.Context, pid int) ([]string, bool) {
				if pid == inboxACP {
					t.Errorf("BrainHolders inspected files of external Inbox ACP worker pid %d", pid)
				}
				if pid == live {
					return []string{"/a/brain/" + migPbTestID}, true
				}
				return []string{"/a/brain/" + migPbOtherTestID}, true
			},
		}
		open, ok := panebind.BrainHolders(t.Context(), p)
		if !ok || len(open) != 2 || len(open[migPbTestID]) != 1 || open[migPbTestID][0] != live || len(open[migPbOtherTestID]) != 1 || open[migPbOtherTestID][0] != unreadPID {
			t.Fatalf("BrainHolders = %v (ok=%v), want live + unreadPID only", open, ok)
		}
	})
}

// Migrated from server/internal/node/agybrain_test.go (#41307, W13-4E).
// On a busy machine, several terminal processes can exhaust the shared
// presence budget even when each individual file list is readily available.
// An inconclusive scan blocks even an unrelated Companion's first message.
func TestAgyBrainHoldersShareProbeBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := panebind.BrainHoldersPorts{
			Agent:   "agy",
			RootPid: os.Getpid(),
			ListProcs: func(context.Context) (map[int]panebind.Proc, error) {
				return map[int]panebind.Proc{42101: {Cmd: "agy"}, 42102: {Cmd: "agy"}, 42103: {Cmd: "agy"}, 42104: {Cmd: "agy"}}, nil
			},
			IsACP: func(pid int) bool { return pid == 42104 },
			Alive: func(int) bool { return true },
			OpenFiles: func(ctx context.Context, pid int) ([]string, bool) {
				if pid == 42104 {
					t.Error("examined the companion's own worker")
				}
				select {
				case <-ctx.Done():
					return nil, false
				case <-time.After(panebind.ProbeTimeout * 2 / 5):
				}
				if pid == 42101 {
					return []string{"/root/brain/" + migPbTestID}, true
				}
				return nil, true
			},
		}
		ctx, cancel := context.WithTimeout(t.Context(), panebind.ProbeTimeout)
		defer cancel()
		open, ok := panebind.BrainHolders(ctx, p)
		if !ok || len(open[migPbTestID]) != 1 || panebind.BrainState(panebind.LockMissing, migPbOtherTestID+".lock", open, ok) != panebind.LockMissing {
			t.Fatalf("presence timed out or lost a terminal holder: ok=%v, open=%v", ok, open)
		}
	})
}

// Migrated from server/internal/node/agybrain_test.go (#41307, W13-4E).
func TestAgyBrainHoldersMultipleBatches(t *testing.T) {
	live := os.Getppid()
	p := panebind.BrainHoldersPorts{
		Agent:   "agy",
		RootPid: os.Getpid(),
		ListProcs: func(context.Context) (map[int]panebind.Proc, error) {
			ps := map[int]panebind.Proc{live: {PPID: 1, Cmd: "agy"}}
			for i := range 8 {
				ps[(1<<30)+i] = panebind.Proc{PPID: 1, Cmd: "agy"}
			}
			return ps, nil
		},
		IsACP: func(int) bool { return false },
		Alive: func(pid int) bool { return pid == live },
		OpenFiles: func(_ context.Context, pid int) ([]string, bool) {
			if pid == 1<<30 {
				return nil, false
			} // exited between enumeration and inspection
			return []string{"/a/brain/" + migPbTestID}, true
		},
	}
	if open, ok := panebind.BrainHolders(t.Context(), p); !ok || len(open[migPbTestID]) != 8 {
		t.Fatalf("missed holders across batches: %v, %v", open, ok)
	}
	p.OpenFiles = func(_ context.Context, pid int) ([]string, bool) { return nil, pid != live }
	if _, ok := panebind.BrainHolders(t.Context(), p); ok {
		t.Fatal("incomplete scan treated a live process as absent")
	}
}
