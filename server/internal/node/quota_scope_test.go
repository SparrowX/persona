package node

import (
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgyProfileRuntimeScopeSurvivesUpdatesHistoryAndReconnect(t *testing.T) {
	host := &runtimeConn{hello: runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent}}
	node := &Node{state: newState()}
	row := proto.Session{SessionID: "agy-limited", Launcher: "agy", TurnErrorKind: proto.TurnErrorUsageLimit}
	offline := normalizeRuntimeSessions(host, []proto.Session{row})[0]
	node.state.merge(map[string]sessionState{row.SessionID: {Launcher: "agy@work"}})
	node.decorateState(&offline, false)
	live := node.normalizeRuntimeSessionsWithForkDenied(host, []proto.Session{row}, nil)[0]
	history := node.normalizeRuntimeRowsWithForkDenied(host, []proto.Session{row}, func(_, text string) string { return text }, nil)[0]
	row.Launcher, row.TurnErrorKind = "", ""
	recovered := node.normalizeRuntimeSessionsWithForkDenied(host, []proto.Session{row}, nil)[0]
	for _, session := range []proto.Session{offline, live, history, recovered} {
		if session.Launcher != "agy@work" || session.QuotaScope() != "agy-profile:work" {
			t.Fatalf("launcher %q, scope %q", session.Launcher, session.QuotaScope())
		}
	}
}

func TestLauncherQuotaScopesUseConfiguredAccountInstances(t *testing.T) {
	dir := t.TempDir()
	first, second := filepath.Join(dir, "one"), filepath.Join(dir, "two")
	rows := launcherQuotaScopes([]proto.Launcher{
		{Name: "claude-first", ConfigDir: first},
		{Name: "claude-same", ConfigDir: first},
		{Name: "claude-second", ConfigDir: second},
		{Name: "unknown"},
	})
	if rows[0].QuotaScope == "" || rows[0].QuotaScope != rows[1].QuotaScope ||
		rows[0].QuotaScope == rows[2].QuotaScope || rows[3].QuotaScope != "" {
		t.Fatalf("Claude accounts: %+v", rows)
	}
	aliases, _ := parseCodexAliases("one\x1fCODEX_HOME=" + first + "\x1fcodex\x1f\x1etwo\x1fCODEX_HOME=" + second + "\x1fcodex\x1f")
	if len(aliases) != 2 || aliases[0].QuotaScope != quotaProfileScope("codex", first) ||
		aliases[1].QuotaScope != quotaProfileScope("codex", second) || aliases[0].QuotaScope == aliases[1].QuotaScope {
		t.Fatalf("Codex accounts: %+v", aliases)
	}
	if runtimeQuotaScope("runtime-a", "same-launcher") == runtimeQuotaScope("runtime-b", "same-launcher") {
		t.Fatal("two registered runtime instances share a quota scope")
	}
}
