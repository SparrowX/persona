package agy_test

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
)

func TestDesktopDataRootsFor(t *testing.T) {
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", "")
	if got := agy.DesktopDataRootsFor(""); len(got) != 0 {
		t.Fatalf("DesktopDataRootsFor(\"\") = %v, want empty", got)
	}
	home := t.TempDir()
	wantDefault := []string{
		filepath.Join(home, ".gemini", "antigravity"),
		filepath.Join(home, ".gemini", "antigravity-ide"),
	}
	if got := agy.DesktopDataRootsFor(home); !slices.Equal(got, wantDefault) {
		t.Fatalf("DesktopDataRootsFor(home) = %v, want %v", got, wantDefault)
	}
	custom := filepath.Join(t.TempDir(), "custom-desktop")
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", "  "+custom+"  ")
	if got := agy.DesktopDataRootsFor(""); !slices.Equal(got, []string{custom}) {
		t.Fatalf("DesktopDataRootsFor(env) = %v, want [%s]", got, custom)
	}
}

func TestReadDesktopHubPIDsValidation(t *testing.T) {
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", "")
	home := t.TempDir()
	daemonDir := filepath.Join(home, ".gemini", "antigravity", "daemon")
	if err := os.MkdirAll(daemonDir, 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string, mode os.FileMode) string {
		t.Helper()
		p := filepath.Join(daemonDir, name)
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" {
			if err := os.Chmod(p, mode); err != nil {
				t.Fatal(err)
			}
		}
		return p
	}

	write("hub_51234.json", `{"pid":7777,"httpPort":51234,"csrfToken":"tok"}`, 0o600)
	// Stale/dead hub descriptor is ignored even when file invariants pass.
	write("hub_51237.json", `{"pid":7778,"httpPort":51237,"csrfToken":"tok"}`, 0o600)
	// Mismatched port is ignored.
	write("hub_51235.json", `{"pid":8888,"httpPort":51239,"csrfToken":"tok"}`, 0o600)
	// Out-of-range port is ignored.
	write("hub_99999.json", `{"pid":8889,"httpPort":99999,"csrfToken":"tok"}`, 0o600)
	// Empty CSRF token is ignored.
	write("hub_51240.json", `{"pid":7779,"httpPort":51240,"csrfToken":"   "}`, 0o600)
	// PID <= 1 or self PID is ignored.
	write("hub_51241.json", `{"pid":1,"httpPort":51241,"csrfToken":"tok"}`, 0o600)
	write("hub_51242.json", fmt.Sprintf(`{"pid":%d,"httpPort":51242,"csrfToken":"tok"}`, os.Getpid()), 0o600)
	// Oversized descriptor (>16384 bytes) is ignored.
	write("hub_51243.json", `{"pid":7780,"httpPort":51243,"csrfToken":"`+strings.Repeat("a", 17000)+`"}`, 0o600)
	// Non-hub filename is ignored.
	write("other_51244.json", `{"pid":7781,"httpPort":51244,"csrfToken":"tok"}`, 0o600)
	// World-readable file is ignored on Unix.
	if runtime.GOOS != "windows" {
		write("hub_51236.json", `{"pid":9999,"httpPort":51236,"csrfToken":"tok"}`, 0o644)
	}
	// Symlink descriptor is ignored.
	outside := filepath.Join(t.TempDir(), "hub_51245.json")
	if err := os.WriteFile(outside, []byte(`{"pid":7782,"httpPort":51245,"csrfToken":"tok"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Symlink(outside, filepath.Join(daemonDir, "hub_51245.json"))

	alive := func(pid, port int) bool {
		return pid != 7778
	}
	pids := agy.ReadDesktopHubPIDs(home, alive)
	if !slices.Equal(pids, []int{7777}) {
		t.Fatalf("ReadDesktopHubPIDs = %v, want [7777]", pids)
	}
	if got := agy.ReadDesktopHubPIDs(home, nil); got != nil {
		t.Fatalf("ReadDesktopHubPIDs(nil alive) = %v, want nil", got)
	}
}

func TestReadDesktopHubPIDsIDEAndEnvDir(t *testing.T) {
	alwaysAlive := func(int, int) bool { return true }
	writeHub := func(t *testing.T, root string, port, pid int) {
		t.Helper()
		daemonDir := filepath.Join(root, "daemon")
		if err := os.MkdirAll(daemonDir, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(daemonDir, fmt.Sprintf("hub_%d.json", port))
		raw := fmt.Sprintf(`{"pid":%d,"httpPort":%d,"csrfToken":"tok"}`, pid, port)
		if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("discovers antigravity-ide descriptor when default antigravity dir is absent", func(t *testing.T) {
		t.Setenv("ANTIGRAVITY_APP_DATA_DIR", "")
		home := t.TempDir()
		writeHub(t, filepath.Join(home, ".gemini", "antigravity-ide"), 52001, 4100)

		if pids := agy.ReadDesktopHubPIDs(home, alwaysAlive); !slices.Equal(pids, []int{4100}) {
			t.Fatalf("ReadDesktopHubPIDs(ide only) = %v, want [4100]", pids)
		}
	})

	t.Run("merges and deduplicates both antigravity and antigravity-ide descriptors", func(t *testing.T) {
		t.Setenv("ANTIGRAVITY_APP_DATA_DIR", "")
		home := t.TempDir()
		writeHub(t, filepath.Join(home, ".gemini", "antigravity"), 52001, 4100)
		writeHub(t, filepath.Join(home, ".gemini", "antigravity-ide"), 52002, 4200)
		writeHub(t, filepath.Join(home, ".gemini", "antigravity-ide"), 52003, 4100)

		if pids := agy.ReadDesktopHubPIDs(home, alwaysAlive); !slices.Equal(pids, []int{4100, 4200}) {
			t.Fatalf("ReadDesktopHubPIDs(both) = %v, want [4100 4200]", pids)
		}
	})

	t.Run("scopes strictly to ANTIGRAVITY_APP_DATA_DIR when set", func(t *testing.T) {
		home := t.TempDir()
		customDir := filepath.Join(t.TempDir(), "custom-agy-desktop")
		writeHub(t, filepath.Join(home, ".gemini", "antigravity"), 52001, 4100)
		writeHub(t, customDir, 52003, 4300)
		t.Setenv("ANTIGRAVITY_APP_DATA_DIR", customDir)

		if pids := agy.ReadDesktopHubPIDs(home, alwaysAlive); !slices.Equal(pids, []int{4300}) {
			t.Fatalf("ReadDesktopHubPIDs(env) = %v, want [4300]", pids)
		}
		if pids := agy.ReadDesktopHubPIDs("", alwaysAlive); !slices.Equal(pids, []int{4300}) {
			t.Fatalf("ReadDesktopHubPIDs(empty home, env set) = %v, want [4300]", pids)
		}
	})
}
