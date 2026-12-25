//go:build linux

package sandbox

import "syscall"

// executableByCurrentUser asks the kernel whether the current process may execute path. Mode bits alone accept a
// 0700 helper owned by another user, which then fails to exec after the sandbox setup has started.
func executableByCurrentUser(path string) bool {
	return syscall.Access(path, 1) == nil
}
