package sandboxinit

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	// DefaultOOMScoreAdj is the default Linux /proc/<pid>/oom_score_adj applied to
	// extension processes so OOM killers evict runaway extensions before persona-hub
	// and persona-manager.
	DefaultOOMScoreAdj = 500
	// MaxOOMScoreAdj is the maximum valid Linux oom_score_adj value.
	MaxOOMScoreAdj = 1000
)

// ErrOOMUnsupported indicates the current platform does not support /proc oom_score_adj.
var ErrOOMUnsupported = errors.New("oom_score_adj is unsupported on this platform")

// ClampOOMScoreAdj clamps v into the safe unprivileged range [0, MaxOOMScoreAdj].
// Negative values require CAP_SYS_RESOURCE and would protect extensions over the hub,
// so anything <= 0 disables adjustment.
func ClampOOMScoreAdj(v int) int {
	if v <= 0 {
		return 0
	}
	if v > MaxOOMScoreAdj {
		return MaxOOMScoreAdj
	}
	return v
}

// runOOMScoreAdjExec applies a positive Linux oom_score_adj to itself, degrading safely
// with a diagnostic warning on unsupported kernels or restricted procfs, then execs the
// target command in place so bwrap, __sandbox-run, and the extension inherit the score
// with zero extra persistent processes and no fork race.
func runOOMScoreAdjExec(args []string, stderr io.Writer) int {
	if len(args) < 3 || args[1] != "--" {
		fmt.Fprintln(stderr, "sandbox: --oom-score-adj <0..1000> -- <command> …")
		return 2
	}
	score, err := strconv.Atoi(args[0])
	if err != nil || score < 0 || score > MaxOOMScoreAdj {
		fmt.Fprintf(stderr, "sandbox: invalid oom_score_adj %q (want 0..%d)\n", args[0], MaxOOMScoreAdj)
		return 2
	}
	if score > 0 {
		if err := ApplySelfOOMScoreAdj(score); err != nil && !errors.Is(err, ErrOOMUnsupported) {
			fmt.Fprintf(stderr, "sandbox: oom_score_adj=%d degraded: %v\n", score, err)
		}
	}
	target := args[2]
	if !filepath.IsAbs(target) && !strings.ContainsRune(target, filepath.Separator) {
		resolved, err := exec.LookPath(target)
		if err != nil {
			fmt.Fprintf(stderr, "sandbox: %v\n", err)
			return 127
		}
		target = resolved
	}
	if err := execTarget(target, args[2:], os.Environ()); err != nil {
		fmt.Fprintf(stderr, "sandbox: %v\n", err)
		return 127
	}
	return 0
}
