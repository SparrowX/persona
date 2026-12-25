//go:build !windows

package agy

import (
	"os"
	"syscall"
)

// DesktopFileOwnedByCurrentUser reports whether info describes a non-group/world
// accessible file owned by the current user on Unix systems.
func DesktopFileOwnedByCurrentUser(info os.FileInfo) bool {
	if info == nil || info.Mode().Perm()&0o077 != 0 {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	return int(st.Uid) == os.Getuid()
}
