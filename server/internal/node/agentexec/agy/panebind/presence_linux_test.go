//go:build linux

package panebind_test

// Migrated from server/internal/node/agypresence_linux_test.go (#41307 / #33387, W13-4G).
// These are the pure Linux /proc/locks presence tests: real LOCK_EX vs LOCK_SH detection,
// batch sweep consistency, unreadable /proc/locks transcript-activity fallback, and
// stat-before-read ordering via a named pipe.

import (
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
)

// On Linux, HeldWith + PresenceLockStateAt reads /proc/locks without calling flock: a real LOCK_EX holder is detected,
// a released lock or shared LOCK_SH is not, and an unreadable /proc/locks falls back cleanly to recent transcript
// writes (#14561).
func TestAgyPresenceHeldLinuxProcLocks(t *testing.T) {
	if _, err := os.ReadFile(panebind.DefaultProcLocksPath); err != nil {
		t.Skipf("/proc/locks unreadable in this environment: %v", err)
	}

	dir := t.TempDir()
	held := func(procLocksPath string, now time.Time) bool {
		return panebind.HeldWith(dir, migPbTestID, agytranscript.TranscriptPath, agytranscript.FullTranscriptPath, now,
			func(path string) panebind.LockState {
				return panebind.PresenceLockStateAt(path, procLocksPath)
			}, nil)
	}

	if held(panebind.DefaultProcLocksPath, time.Now()) {
		t.Fatal("no lock file: held")
	}

	release := presenceLockFile(t, dir, migPbTestID)
	if !held(panebind.DefaultProcLocksPath, time.Now()) {
		t.Fatal("a real LOCK_EX presence lock read as free via /proc/locks")
	}

	release()
	// Even with a fresh transcript, Linux /proc/locks definitively knows the lock is free.
	migPbWriteTranscriptAt(t, dir, migPbTestID, agytranscript.TranscriptPath, time.Now())
	if held(panebind.DefaultProcLocksPath, time.Now()) {
		t.Fatal("released presence lock read as held via /proc/locks")
	}

	// A shared LOCK_SH lock is not an agy CLI exclusive presence lock.
	f, err := os.Open(filepath.Join(dir, "presence", migPbTestID+".lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if held(panebind.DefaultProcLocksPath, time.Now()) {
		t.Fatal("shared LOCK_SH lock read as held")
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)

	// Unreadable /proc/locks falls back to transcript activity without calling flock.
	missingTable := filepath.Join(dir, "nonexistent-proc-locks")
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	migPbWriteTranscriptAt(t, dir, migPbTestID, agytranscript.TranscriptPath, now.Add(-5*time.Second))
	if !held(missingTable, now) {
		t.Fatal("unreadable /proc/locks with recent transcript write read as free")
	}
	migPbWriteTranscriptAt(t, dir, migPbTestID, agytranscript.TranscriptPath, now.Add(-2*time.Minute))
	if held(missingTable, now) {
		t.Fatal("unreadable /proc/locks with stale transcript read as held")
	}
}

// The session list's sweep reads /proc/locks once for all the lock files it asks about (#21257): a held lock, one a CLI
// left behind and a missing one read as the single probe reads each, and with /proc/locks unreadable the files that
// exist are unknown and a missing one is still missing.
func TestAgyPresenceLockStatesLinux(t *testing.T) {
	if _, err := os.ReadFile(panebind.DefaultProcLocksPath); err != nil {
		t.Skipf("/proc/locks unreadable in this environment: %v", err)
	}
	dir := t.TempDir()
	const missing = "33333333-4444-4555-8666-777777777777"
	presenceLockFile(t, dir, migPbTestID)
	presenceLockFile(t, dir, migPbOtherTestID)()
	var paths []string
	for _, id := range []string{migPbTestID, migPbOtherTestID, missing} {
		paths = append(paths, filepath.Join(dir, "presence", id+".lock"))
	}
	want := []panebind.LockState{panebind.LockHeld, panebind.LockFree, panebind.LockMissing}
	if got := panebind.PresenceLockStates(paths); !slices.Equal(got, want) {
		t.Fatalf("swept %v, want %v", got, want)
	}
	for i, p := range paths {
		if got := panebind.PresenceLockState(p); got != want[i] {
			t.Fatalf("%s alone: %v, want %v", filepath.Base(p), got, want[i])
		}
	}
	if got := panebind.PresenceLockStates(nil); len(got) != 0 {
		t.Fatalf("nothing asked: %v", got)
	}

	missingTable := filepath.Join(dir, "nonexistent-proc-locks")
	if got := panebind.PresenceLockStatesAt(paths, missingTable); !slices.Equal(got, []panebind.LockState{panebind.LockUnknown, panebind.LockUnknown, panebind.LockMissing}) {
		t.Fatalf("with /proc/locks unreadable: %v", got)
	}
}

// The sweep stats every lock file before it reads /proc/locks, as the single probe does for its one: a lock file an
// agy CLI creates while the table is read reads as missing, never as free. Here /proc/locks is a pipe, and the second
// lock file appears once the sweep opens it.
func TestAgyPresenceLockStatesStatsBeforeReading(t *testing.T) {
	dir := t.TempDir()
	presenceLockFile(t, dir, migPbTestID)() // a CLI had it and left
	late := filepath.Join(dir, "presence", migPbOtherTestID+".lock")
	table := filepath.Join(dir, "locks")
	if err := syscall.Mkfifo(table, 0o600); err != nil {
		t.Skipf("no named pipe here: %v", err)
	}
	wrote := make(chan error, 1)
	go func() {
		w, err := os.OpenFile(table, os.O_WRONLY, 0) // waits for the sweep to open the table
		if err != nil {
			wrote <- err
			return
		}
		err = os.WriteFile(late, nil, 0o600) // a CLI starts on the second conversation meanwhile
		_ = w.Close()                        // an empty table: nobody holds a lock
		wrote <- err
	}()
	t.Cleanup(func() { // release the writer if the sweep never opened the table
		if r, err := os.OpenFile(table, os.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = r.Close()
		}
	})
	got := panebind.PresenceLockStatesAt([]string{filepath.Join(dir, "presence", migPbTestID+".lock"), late}, table)
	select {
	case err := <-wrote:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("the sweep never read the table: %v", got)
	}
	if want := []panebind.LockState{panebind.LockFree, panebind.LockMissing}; !slices.Equal(got, want) {
		t.Fatalf("swept %v, want %v: the second file was stat-ed after the table was read", got, want)
	}
}
