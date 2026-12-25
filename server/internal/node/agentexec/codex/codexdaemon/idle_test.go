package codexdaemon_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhooks"
	"github.com/nwverse/persona/server/internal/proto"
)

// Migrated active-turn classification matrix from node/codex_daemon_socket_test.go (Refs #41307, W13-5F).
// Covers all 15 scenarios against codexdaemon.HomeHasActiveTurn directly without *Node.
func TestHomeHasActiveTurnMatrix(t *testing.T) {
	const (
		home      = "/home/example/.codex"
		otherHome = "/home/other/.codex"
		threadID  = "11111111-2222-3333-4444-555555555555"
		freshFor  = 2 * time.Minute
	)
	now := time.Unix(1700000000, 0)
	rollout := filepath.Join(home, "sessions", "2026", "12", "25", "rollout-"+threadID+".jsonl")

	within := func(child, root string) bool {
		rel, err := filepath.Rel(root, child)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}

	for _, kind := range []string{
		"quiet unverified rollout",
		"turn id",
		"working",
		"starting",
		"pending ask",
		"blocked hook",
		"working hook",
		"quiet live hook",
		"closed hook",
		"subagent",
		"live rollout",
		"unindexed rollout",
		"rollout metadata",
		"closed rollout",
		"other home",
	} {
		t.Run(kind, func(t *testing.T) {
			var remotes []codexdaemon.RemoteState
			var hooks []codexdaemon.HookState
			writers, listed, read, checker := map[int][]string{}, true, true, true
			var indexed []codexdaemon.RolloutSource
			inspections := map[string]codexdaemon.RolloutInspection{}
			desktopTurns := map[string]string{}
			var recent []string

			switch kind {
			case "quiet unverified rollout":
				listed = false
			case "pending ask":
				remotes = []codexdaemon.RemoteState{codexdaemon.NewRemoteState(true, true, 0, 1, nil, nil)}
			case "turn id":
				remotes = []codexdaemon.RemoteState{codexdaemon.NewRemoteState(true, true, 0, 0, nil,
					[]codexdaemon.ThreadState{codexdaemon.NewThreadState(proto.StatusIdle, "turn-1", false)})}
			case "working":
				remotes = []codexdaemon.RemoteState{codexdaemon.NewRemoteState(true, true, 0, 0, nil,
					[]codexdaemon.ThreadState{codexdaemon.NewThreadState(proto.StatusWorking, "", false)})}
			case "starting":
				remotes = []codexdaemon.RemoteState{codexdaemon.NewRemoteState(true, true, 0, 0, nil,
					[]codexdaemon.ThreadState{codexdaemon.NewThreadState(proto.StatusIdle, "", true)})}
			case "blocked hook":
				hooks = []codexdaemon.HookState{codexdaemon.NewHookState(proto.StatusBlocked, codexhooks.EventSubagentStart, false, now, 0)}
			case "working hook":
				hooks = []codexdaemon.HookState{codexdaemon.NewHookState(proto.StatusWorking, codexhooks.EventSubagentStart, false, now, 0)}
			case "quiet live hook":
				hooks = []codexdaemon.HookState{codexdaemon.NewHookState(proto.StatusWorking, codexhooks.EventSubagentStart, false, now.Add(-20*time.Minute), os.Getpid())}
			case "closed hook":
				hooks = []codexdaemon.HookState{codexdaemon.NewHookState(proto.StatusDone, codexhooks.EventSubagentStart, false, now, 0)}
			case "subagent":
				hooks = []codexdaemon.HookState{codexdaemon.NewHookState("", codexhooks.EventSubagentStart, true, now, 0)}
			case "live rollout":
				indexed = []codexdaemon.RolloutSource{codexdaemon.NewRolloutSource(threadID, rollout, threadID, true)}
				inspections[rollout] = codexdaemon.NewRolloutInspection(true, now, false)
				desktopTurns[rollout] = proto.StatusWorking
			case "unindexed rollout":
				recent = []string{rollout}
				inspections[rollout] = codexdaemon.NewRolloutInspection(true, now, false)
				desktopTurns[rollout] = proto.StatusWorking
			case "rollout metadata":
				indexed = []codexdaemon.RolloutSource{codexdaemon.NewRolloutSource(threadID, rollout, threadID, true)}
				inspections[rollout] = codexdaemon.NewRolloutInspection(true, now, true)
				desktopTurns[rollout] = proto.StatusDone
			case "closed rollout":
				indexed = []codexdaemon.RolloutSource{codexdaemon.NewRolloutSource(threadID, rollout, threadID, false)}
				recent = []string{rollout}
				inspections[rollout] = codexdaemon.NewRolloutInspection(true, now, false)
				desktopTurns[rollout] = proto.StatusDone
			case "other home":
				// Active thread lives in otherHome, so the home callback returns nothing for home.
			}

			ports := codexdaemon.NewHomePorts(
				func() time.Time { return now },
				func(h string) string { return h },
				func(h string) []codexdaemon.RemoteState {
					if h == home {
						return remotes
					}
					return nil
				},
				func(h string) []codexdaemon.HookState {
					if h == home {
						return hooks
					}
					return nil
				},
				func() (map[int][]string, bool, bool, bool) { return writers, listed, read, checker },
				func(p string) string { return p },
				within,
				func(h, _ string) string {
					if h == otherHome {
						return ""
					}
					return rollout
				},
				func(h string) []codexdaemon.RolloutSource {
					if h == home {
						return indexed
					}
					return nil
				},
				func(path string) codexdaemon.RolloutInspection { return inspections[path] },
				func(path string) string { return desktopTurns[path] },
				func(h string) ([]string, bool) {
					if h == home {
						return recent, true
					}
					return nil, true
				},
				freshFor,
			)

			wantActive := kind != "other home" && kind != "closed hook" && kind != "closed rollout"
			if got := codexdaemon.HomeHasActiveTurn(home, ports); got != wantActive {
				t.Fatalf("HomeHasActiveTurn(%q) = %v, want %v", kind, got, wantActive)
			}
		})
	}
}
