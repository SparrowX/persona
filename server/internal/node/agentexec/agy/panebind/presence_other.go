//go:build !linux && !darwin

package panebind

import (
	"context"
	"runtime"
)

// PresenceLocks leaves the terminal's conversation unknown on platforms without an open-file probe.
func PresenceLocks(context.Context, int) string { return "" }

// OpenFiles reads nothing on platforms without an open-file probe: no agy counts as having a conversation open.
func OpenFiles(context.Context, int) ([]string, bool) { return nil, true }

// PresenceLockState keeps a stat error distinct from a file whose lock cannot be inspected on this platform.
// Windows can use a Toolhelp process snapshot to establish exit without taking the file lock.
func PresenceLockState(path string) LockState {
	_, state := PresenceFile(path)
	if state == LockUnprobed && runtime.GOOS != "windows" {
		return LockUnknown
	}
	return state
}

// PresenceLockStates is PresenceLockState for each of paths.
func PresenceLockStates(paths []string) []LockState {
	states := make([]LockState, len(paths))
	for i, path := range paths {
		states[i] = PresenceLockState(path)
	}
	return states
}
