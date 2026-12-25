//go:build windows

package agy

import "os"

// DesktopFileOwnedByCurrentUser reports whether info is non-nil on Windows.
func DesktopFileOwnedByCurrentUser(info os.FileInfo) bool {
	return info != nil
}
