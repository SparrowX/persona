package panebind

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

// DefaultProcLocksPath is the Linux kernel lock table inspected by PresenceLockState.
const DefaultProcLocksPath = "/proc/locks"

// PresenceLocks reads the process's open files from /proc.
func PresenceLocks(ctx context.Context, pid int) string {
	files, _ := OpenFiles(ctx, pid)
	return PresenceConversation(files)
}

// OpenFiles returns the paths pid has open from /proc/<pid>/fd; false when they cannot be read.
func OpenFiles(_ context.Context, pid int) ([]string, bool) {
	dir := filepath.Join("/proc", strconv.Itoa(pid), "fd")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, false
	}
	files := make([]string, 0, len(entries))
	for _, e := range entries {
		if target, err := os.Readlink(filepath.Join(dir, e.Name())); err == nil {
			files = append(files, target)
		}
	}
	return files, true
}

// PresenceLockState tests presence/<conversation>.lock without taking flock using /proc/locks (#14561).
func PresenceLockState(path string) LockState {
	return PresenceLockStateAt(path, DefaultProcLocksPath)
}

// PresenceLockStateAt tests presence/<conversation>.lock without taking flock: it stats the lock file and matches its
// (major, minor, inode) against procLocksPath (#14561). If procLocksPath cannot be read, it returns LockUnknown so the
// caller falls back to transcript activity instead of calling flock.
func PresenceLockStateAt(path, procLocksPath string) LockState {
	info, state := PresenceFile(path)
	if info == nil {
		return state
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return LockUnknown
	}
	data, err := os.ReadFile(procLocksPath)
	if err != nil {
		return LockUnknown
	}
	if LocksHasDevIno(data, unix.Major(uint64(st.Dev)), unix.Minor(uint64(st.Dev)), uint64(st.Ino)) {
		return LockHeld
	}
	return LockFree
}

// PresenceLockStates is PresenceLockState for each of paths, reading /proc/locks once.
func PresenceLockStates(paths []string) []LockState {
	return PresenceLockStatesAt(paths, DefaultProcLocksPath)
}

// PresenceLockStatesAt is PresenceLockStateAt for each of paths, with procLocksPath read once for all of them, and
// only when one of the lock files exists. Every file is stat-ed before the read, as PresenceLockStateAt does for its
// one: a lock file an agy CLI creates and takes after the read is then missing, never free.
func PresenceLockStatesAt(paths []string, procLocksPath string) []LockState {
	states := make([]LockState, len(paths))
	files := make([]LockFile, len(paths))
	exist := false
	for i, path := range paths {
		info, state := PresenceFile(path)
		if info == nil {
			states[i] = state
			continue
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			states[i] = LockUnknown
			continue
		}
		files[i], exist = LockFile{Major: unix.Major(uint64(st.Dev)), Minor: unix.Minor(uint64(st.Dev)), Ino: uint64(st.Ino)}, true
		states[i] = LockFree // until /proc/locks says otherwise
	}
	if !exist {
		return states
	}
	data, err := os.ReadFile(procLocksPath)
	var held map[LockFile]bool
	if err == nil {
		held = LocksHeld(data)
	}
	for i := range paths {
		if states[i] != LockFree {
			continue
		}
		switch {
		case err != nil:
			states[i] = LockUnknown
		case held[files[i]]:
			states[i] = LockHeld
		}
	}
	return states
}
