//go:build !linux

package sandbox

// executableByCurrentUser leaves non-Linux hosts to the mode-bit check and exec error reporting they already had.
func executableByCurrentUser(string) bool {
	return true
}
