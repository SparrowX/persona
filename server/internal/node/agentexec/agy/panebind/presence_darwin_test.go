package panebind_test

// Migrated from server/internal/node/agypresence_darwin_test.go (#41307 / #33387, W13-4D).

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
)

// #18988: on macOS the probe reads a terminal agy's flock through F_GETLK instead of answering unknown, so an idle
// terminal still keeps the companion off its conversation.
func TestAgyPresenceLockStateDarwin(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "presence", migPbTestID+".lock")
	if got := panebind.PresenceLockState(path); got != panebind.LockMissing {
		t.Fatalf("no file: got %d, want missing", got)
	}
	release := presenceLockFile(t, dir, migPbTestID)
	if got := panebind.PresenceLockState(path); got != panebind.LockHeld {
		t.Fatalf("flock held: got %d, want held", got)
	}
	if !panebind.HeldWith(dir, migPbTestID, agytranscript.TranscriptPath, agytranscript.FullTranscriptPath, time.Now(), panebind.PresenceLockState, nil) {
		t.Fatal("agyPresenceHeld: an idle terminal's lock must count as held")
	}
	release()
	if got := panebind.PresenceLockState(path); got != panebind.LockFree {
		t.Fatalf("flock released: got %d, want free", got)
	}
	if err := os.Mkdir(filepath.Join(dir, "presence", "d.lock"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := panebind.PresenceLockState(filepath.Join(dir, "presence", "d.lock")); got != panebind.LockMissing {
		t.Fatalf("directory: got %d, want missing", got)
	}
}

func TestAgyPresenceForPaneSharesProbeDeadlineDarwin(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	wantDeadline, _ := ctx.Deadline()
	probes := 0
	runLsof := func(probeCtx context.Context, args ...string) ([]byte, int, error) {
		probes++
		if deadline, ok := probeCtx.Deadline(); !ok || !deadline.Equal(wantDeadline) || probeCtx.Err() != nil {
			t.Fatalf("lsof deadline = %v, want the active pane deadline %v", deadline, wantDeadline)
		}
		if slices.Equal(args, []string{"-n", "-P", "-p", "1233", "-Fn"}) {
			return nil, 1, nil
		}
		if !slices.Equal(args, []string{"-n", "-P", "-p", "1234", "-Fn"}) {
			t.Fatalf("unexpected lsof arguments: %q", args)
		}
		return []byte("p1234\nf3\nn/dev/null\nf4\nn/tmp/agy data/presence/" + migPbTestID + ".lock\n"), 0, nil
	}
	paneProcs := func(context.Context) ([]int, error) { return []int{1233, 1234}, nil }
	presenceOf := func(pctx context.Context, pid int) string {
		return panebind.PresenceLocksWithLsof(pctx, pid, runLsof)
	}
	if got := panebind.PresenceForPane(ctx, paneProcs, presenceOf); got != migPbTestID || probes != 2 {
		t.Errorf("got session %q after %d probes, want %s after two", got, probes, migPbTestID)
	}
}

func TestAgyPresenceScanSupportedDarwin(t *testing.T) {
	if !panebind.PresenceScanSupported() {
		t.Fatal("presence scans should be supported on macOS")
	}
}
