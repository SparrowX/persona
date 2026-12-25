//go:build linux

package sandboxinit

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// procSelfOOMScoreAdj is the procfs path updated before execing a sandboxed child; tests replace it.
var procSelfOOMScoreAdj = "/proc/self/oom_score_adj"

// ApplySelfOOMScoreAdj raises the current process's Linux oom_score_adj to at least score.
// Because oom_score_adj is inherited across fork and execve, applying it before bwrap runs
// ensures bwrap, __sandbox-run (whose /proc is read-only), and the extension process tree
// all inherit the higher OOM eviction priority without any fork race.
func ApplySelfOOMScoreAdj(score int) error {
	score = ClampOOMScoreAdj(score)
	if score == 0 {
		return nil
	}
	if raw, err := os.ReadFile(procSelfOOMScoreAdj); err == nil {
		if cur, perr := strconv.Atoi(strings.TrimSpace(string(raw))); perr == nil && cur >= score {
			return nil
		}
	}
	return os.WriteFile(procSelfOOMScoreAdj, []byte(fmt.Sprintf("%d\n", score)), 0)
}
