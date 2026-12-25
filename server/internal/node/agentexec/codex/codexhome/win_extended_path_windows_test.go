//go:build windows

package codexhome_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
)

// TestWindowsExtendedLengthRolloutPathPredicates covers the pure Windows
// extended-length (\\?\) path checks migrated from
// server/internal/node/codex_win_extended_path_windows_test.go.
func TestWindowsExtendedLengthRolloutPathPredicates(t *testing.T) {
	home := localpath.ResolveExisting(filepath.Clean(localpath.StripWinExtendedPath(t.TempDir())), filepath.EvalSymlinks)
	const threadID = "01961234-5678-7000-8000-000000000010"
	rollout := filepath.Join(home, "sessions", "2026", "12", "14", "rollout-2026-12-14T10-00-00-"+threadID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(rollout), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rollout, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	verbatimRollout := `\\?\` + rollout

	if !codexhome.AssistantRolloutIn(home, verbatimRollout) {
		t.Fatalf("AssistantRolloutIn(%q, %q) = false, want true", home, verbatimRollout)
	}
	if !codexdesktop.PathWithin(verbatimRollout, home) || !codexdesktop.PathWithin(strings.ToLower(verbatimRollout), home) {
		t.Fatalf("PathWithin(%q, %q) = false, want true", verbatimRollout, home)
	}
	if got := localpath.ResolveExisting(verbatimRollout, filepath.EvalSymlinks); got != rollout {
		t.Fatalf("ResolveExisting(%q) = %q, want %q", verbatimRollout, got, rollout)
	}
}
