package codexhome_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
	"github.com/nwverse/persona/server/internal/proto"
)

// Two panes show the same title, which names an indexed thread one of them already runs. The other pane may not stay
// on its stale reported thread: ResolvePane must return an empty match when byTitle reports the title is already claimed.
func TestResolvePaneTitleAlreadyClaimedDoesNotKeepStaleThread(t *testing.T) {
	const (
		home     = "/home/example/.codex"
		reported = "0a000000-0000-4000-8000-000000000051"
		claimed  = "0a000000-0000-4000-8000-000000000052"
		cwd      = "/work/repo"
	)
	resumedPane := host.Agent{
		Agent: "codex", PaneID: "w4:p2", TabID: "w4:t2", Cwd: cwd, ForegroundCwd: cwd,
		Title: "Already open | repo", AgentStatus: proto.StatusIdle,
		AgentSession: &host.AgentSession{Kind: "id", Value: reported},
	}
	taken := map[string]host.Agent{
		claimed: {Agent: "codex", PaneID: "w4:p1", Cwd: cwd, Title: "Already open | repo"},
	}

	ports := codexhome.NewPanePorts(
		func(_ string, id string) (string, string) { return id, "/rollout/" + id + ".jsonl" },
		func(string) (string, string, string, bool) { return "", "", "", false },
		func() string { return home },
		func(string) (map[string]string, map[string][]string) { return nil, nil },
		func(string, string) string { return "" },
		func(string, string) (string, bool) { return "", false },
		func([]int) (map[int][]string, bool) { return nil, false },
		func(host.Agent) []int { return nil },
		func(_, id, _ string) string { return id },
		func(_, id string) string { return id },
		func(string, host.Agent) string { return "" },
		func(_ string, _ host.Agent, _ string, gotTaken map[string]host.Agent) (string, bool) {
			if _, ok := gotTaken[claimed]; ok {
				return "", true
			}
			return claimed, false
		},
		func(_, thread, _ string) (string, bool) { return thread, true },
		func(string, string) string { return "" },
		func(string, string, func(string) bool) bool { return false },
	)

	q := codexhome.NewPaneQuery(home, reported, "", resumedPane.Title, "", false, true, false)
	if match := codexhome.ResolvePane(q, resumedPane, taken, ports); match.ID() != "" {
		t.Fatalf("pane whose title names another pane's thread stayed on %q, want empty match", match.ID())
	}
	// When no other pane has claimed the titled thread, ResolvePane switches to it.
	if match := codexhome.ResolvePane(q, resumedPane, map[string]host.Agent{}, ports); match.ID() != claimed {
		t.Fatalf("unclaimed titled thread resolved to %q, want %q", match.ID(), claimed)
	}
}
