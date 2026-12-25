//go:build !linux

package sandboxinit

// procSelfOOMScoreAdj mirrors the Linux procfs test seam so cross-platform tests compile outside Linux.
var procSelfOOMScoreAdj = "/proc/self/oom_score_adj"

// ApplySelfOOMScoreAdj reports ErrOOMUnsupported on non-Linux systems so callers degrade silently.
func ApplySelfOOMScoreAdj(score int) error {
	if ClampOOMScoreAdj(score) == 0 {
		return nil
	}
	return ErrOOMUnsupported
}
