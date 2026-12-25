//go:build !linux && !darwin && !windows

package procinfo

// Parent: not known here.
func Parent(int) (int, error) { return 0, ErrUnknown }
