package panebind

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// runLsofDefault reports process exit codes separately from execution and context errors.
func runLsofDefault(ctx context.Context, args ...string) ([]byte, int, error) {
	out, err := exec.CommandContext(ctx, "/usr/sbin/lsof", args...).Output()
	if ctx.Err() != nil {
		return nil, -1, ctx.Err()
	}
	if exit, ok := err.(*exec.ExitError); ok {
		return out, exit.ExitCode(), nil
	}
	return out, 0, err
}

// PresenceLocks returns the conversation whose presence lock or brain directory pid holds open on macOS.
func PresenceLocks(ctx context.Context, pid int) string {
	return PresenceLocksWithLsof(ctx, pid, runLsofDefault)
}

// PresenceLocksWithLsof is PresenceLocks with an injectable lsof runner for deterministic tests.
func PresenceLocksWithLsof(ctx context.Context, pid int, run func(context.Context, ...string) ([]byte, int, error)) string {
	files, _ := OpenFilesWithLsof(ctx, pid, run)
	return PresenceConversation(files)
}

// OpenFiles returns the paths pid has open from lsof; false when lsof cannot tell (it exits 1 for a process gone too).
func OpenFiles(ctx context.Context, pid int) ([]string, bool) {
	return OpenFilesWithLsof(ctx, pid, runLsofDefault)
}

// OpenFilesWithLsof is OpenFiles with an injectable lsof runner.
func OpenFilesWithLsof(ctx context.Context, pid int, run func(context.Context, ...string) ([]byte, int, error)) ([]string, bool) {
	out, code, err := run(ctx, "-n", "-P", "-p", strconv.Itoa(pid), "-Fn")
	if err != nil || code != 0 {
		return nil, false
	}
	var files []string
	for line := range strings.SplitSeq(string(out), "\n") {
		if path, ok := strings.CutPrefix(line, "n"); ok {
			files = append(files, path)
		}
	}
	return files, true
}

// PresenceLockState tests presence/<conversation>.lock without taking flock (#14561). macOS keeps flock and fcntl
// locks in one list per file, so F_GETLK answers a flock another process holds as a conflicting write lock, and asking
// takes no lock that a starting agy's LOCK_EX|LOCK_NB could meet (#18988). Without it an idle terminal agy looked free.
func PresenceLockState(path string) LockState {
	f, err := os.Open(path)
	if err != nil {
		if _, state := PresenceFile(path); state == LockMissing {
			return state
		}
		return LockUnknown
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return LockUnknown
	}
	if info.IsDir() {
		return LockMissing
	}
	lk := unix.Flock_t{Type: unix.F_WRLCK, Whence: 0}
	if err := unix.FcntlFlock(f.Fd(), unix.F_GETLK, &lk); err != nil {
		return LockUnknown
	}
	if lk.Type == unix.F_UNLCK {
		return LockFree
	}
	return LockHeld
}

// PresenceLockStates is PresenceLockState for each of paths: F_GETLK asks one file at a time.
func PresenceLockStates(paths []string) []LockState {
	states := make([]LockState, len(paths))
	for i, path := range paths {
		states[i] = PresenceLockState(path)
	}
	return states
}
