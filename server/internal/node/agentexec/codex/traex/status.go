package traex

import (
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// paneEnvRes caches compiled pane-environment regexes per variable name.
var paneEnvRes sync.Map // name -> *regexp.Regexp

// PaneEnvRe returns the cached regex finding a host's pane variable (host.PaneEnv)
// in a process's environment, NUL- (Linux) or space-separated (ps -E).
func PaneEnvRe(name string) *regexp.Regexp {
	if re, ok := paneEnvRes.Load(name); ok {
		return re.(*regexp.Regexp)
	}
	re, _ := paneEnvRes.LoadOrStore(name, regexp.MustCompile(`(?:^|[\x00\s])`+regexp.QuoteMeta(name)+`=([^\x00\s]+)`))
	return re.(*regexp.Regexp)
}

// TitleWorking reports whether a terminal title carries a leading Braille
// spinner rune indicating an active turn.
func TitleWorking(rawTitle string) bool {
	r := []rune(strings.TrimSpace(rawTitle))
	return len(r) > 0 && r[0] >= 0x2800 && r[0] <= 0x28FF
}

// nativeStatus maps a host agent's native status onto the Persona status set,
// hiding the synthetic Idle a classic Herdr pane reports before a session exists.
// customResumeSource is the node's custom-resume source marker.
func nativeStatus(a host.Agent, customResumeSource string) string {
	switch a.AgentStatus {
	case proto.StatusWorking, proto.StatusDone, proto.StatusBlocked:
		return a.AgentStatus
	case proto.StatusIdle:
		if host.ParsePane(a.PaneID).Kind != host.Herdr {
			return a.AgentStatus
		}
		if a.AgentSession != nil && a.SessionID() != "" && a.AgentSession.Source != customResumeSource {
			return a.AgentStatus
		}
		return ""
	default:
		return ""
	}
}

// appliedStatus keeps a real foreground Idle from a distinct native reporter;
// otherwise it falls back to nativeStatus.
func appliedStatus(a host.Agent, source, fgSource, customResumeSource string) string {
	if source == fgSource && a.AgentStatus == proto.StatusIdle && a.AgentSession != nil && a.AgentSession.Source != "" && a.AgentSession.Source != customResumeSource {
		return proto.StatusIdle
	}
	return nativeStatus(a, customResumeSource)
}

var workedForRE = lazyre.New(`^\s*(?:─{2,}\s*)?Worked for \d`)

// ScreenStatus classifies the terminal screen (approval/question/dialog blocks;
// an active spinner or "esc to interrupt" works; otherwise done) reusing the
// screen reader that guards sends.
func ScreenStatus(text string) string {
	cs := screen.ReadCodex(text)
	switch cs.View {
	case screen.CodexApproval, screen.CodexQuestion, screen.CodexDialog:
		return proto.StatusBlocked
	}
	if cs.Working {
		return proto.StatusWorking
	}
	lines := strings.Split(screen.Plain(text), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if workedForRE.MatchString(lines[i]) {
			break
		}
		if strings.Contains(lines[i], "esc to interrupt") {
			return proto.StatusWorking
		}
	}
	return proto.StatusDone
}

// ancestorsMost caps the process-tree walk (matches the node lineage bound).
const ancestorsMost = 64

// lineage returns pid and up to ancestorsMost ancestors via parent.
func lineage(pid int, parent func(int) (int, error)) []int {
	var out []int
	for range ancestorsMost {
		out = append(out, pid)
		next, err := parent(pid)
		if err != nil || next <= 1 || next == pid {
			break
		}
		pid = next
	}
	return out
}

// paneThread selects the owner thread for a pane: the preferred id wins when
// present; otherwise the root-most owner's first thread, with an empty result
// when the process tree is incomplete and there are multiple roots.
func paneThread(owners map[int][]string, preferred string, parent func(int) (int, error)) string {
	pids := make([]int, 0, len(owners))
	for pid := range owners {
		pids = append(pids, pid)
	}
	sort.Ints(pids)
	roots := pids
	complete := true
	if len(pids) > 1 { // most panes have one writer process: no process-tree reads needed
		roots = nil
		for _, pid := range pids {
			ancestors := lineage(pid, func(pid int) (int, error) {
				next, err := parent(pid)
				if err != nil {
					complete = false
				}
				return next, err
			})
			if len(ancestors) == ancestorsMost {
				complete = false
			}
			nested := false
			for _, ancestor := range ancestors[1:] {
				if len(owners[ancestor]) > 0 {
					nested = true
					break
				}
			}
			if !nested {
				roots = append(roots, pid)
			}
		}
	}
	for _, pid := range roots {
		for _, id := range owners[pid] {
			if id == preferred {
				return id
			}
		}
	}
	if len(roots) == 0 || !complete && len(roots) > 1 {
		return ""
	}
	return owners[roots[0]][0]
}
