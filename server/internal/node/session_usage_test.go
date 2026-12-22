package node

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/machineops/local/archive/archivetest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const usageSession = "aaaaaaaa-0000-0000-0000-000000012936"

func querySessionUsage(t *testing.T, n *Node, ids ...wireids.SessionID) []proto.SessionUsage {
	t.Helper()
	out, err, handled := n.methods().Dispatch(t.Context(), proto.MethodSessionUsage, mustJSON(proto.SessionUsageParams{SessionIDs: ids}))
	if err != nil || !handled {
		t.Fatalf("usage.sessions: handled=%v, err=%v", handled, err)
	}
	return out.([]proto.SessionUsage)
}

func TestSessionUsageRequestsKeepIdentityAndCacheTiers(t *testing.T) {
	n, home := testNode(t)
	const fork = "bbbbbbbb-0000-0000-0000-000000012936"
	proj := filepath.Join(home, ".claude", "projects", "-work")
	dir := filepath.Join(proj, usageSession, "subagents")
	mkdir(t, filepath.Join(dir, "workflows", "run"))
	first := usageReply("shared", "opus", `{"input_tokens":3,"output_tokens":1,"cache_read_input_tokens":10,"cache_creation_input_tokens":8,"cache_creation":{"ephemeral_1h_input_tokens":5},"speed":"fast"}`)
	last := usageReply("shared", "opus", `{"input_tokens":3,"output_tokens":7,"speed":"fast"}`)
	writeUsageLines(t, filepath.Join(proj, usageSession+".jsonl"), usagePrompt, first, last, usageReply("second", "other", `{"input_tokens":5}`), first)
	writeUsageLines(t, filepath.Join(proj, fork+".jsonl"), usagePrompt, first)
	writeUsageLines(t, filepath.Join(dir, "agent-a.jsonl"), usagePrompt, first, usageReply("child", "other", `{"output_tokens":10}`))
	writeUsageLines(t, filepath.Join(dir, "workflows", "run", "agent-b.jsonl"), usagePrompt, usageReply("workflow", "other", `{"output_tokens":12}`))
	got := querySessionUsage(t, n, usageSession, usageSession, fork, "../escape")
	if len(got) != 3 || !got[0].Found || !got[1].Found || got[2].Found || len(got[0].Rows) != 4 || len(got[1].Rows) != 1 {
		t.Fatalf("sessions: %+v", got)
	}
	r := got[0].Rows[0]
	if r.Model != "opus" || !r.Fast || r.Input != 3 || r.Output != 7 || r.CacheRead != 10 || r.CacheWrite != 8 || r.CacheWrite1h != 5 || r.Day != "2026-11-12" {
		t.Fatalf("token kinds: %+v", r)
	}
	if r.ID == "" || r.ID != got[1].Rows[0].ID || strings.Contains(r.ID, "shared") {
		t.Fatalf("copy identity: %+v", got)
	}
	if got[0].Rows[2].Subagent != "a" || got[0].Rows[3].Subagent != "run/b" {
		t.Fatalf("subagents: %+v", got[0].Rows)
	}
	if independent := querySessionUsage(t, n, fork)[0]; independent.Rows[0] != got[1].Rows[0] {
		t.Fatalf("fork changed when read alone: %+v", independent)
	}
}

func TestSessionUsageRolloutHistory(t *testing.T) {
	for _, agent := range []string{"codex", "traex"} {
		t.Run(agent, func(t *testing.T) {
			n, home := testNode(t)
			const id = "019a0000-0000-7000-8000-000000012936"
			base := filepath.Join(home, ".codex")
			if agent == "traex" {
				base = n.traexHome()
			}
			active := mkdir(t, filepath.Join(base, "sessions", "2026", "11", "12"))
			archive := mkdir(t, filepath.Join(base, "archived_sessions"))
			header := `{"timestamp":"2026-11-12T08:00:00Z","type":"session_meta","payload":{"id":"` + id + `","cwd":"/work"}}`
			turn := `{"type":"turn_context","payload":{"model":"gpt-5.5"}}`
			record := `{"timestamp":"2026-11-12T08:00:01Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":1000,"cached_input_tokens":800,"cache_write_input_tokens":30,"output_tokens":50,"reasoning_output_tokens":20},"total_token_usage":{"total_tokens":1050}}}}`
			writeUsageLines(t, filepath.Join(archive, "rollout-2026-11-12T08-00-00-"+id+".jsonl"), header, turn, record, record)
			writeUsageLines(t, filepath.Join(active, "rollout-2026-11-12T09-00-00-"+id+"_"+usageSession+".jsonl"), header, turn, record, strings.NewReplacer("08:00:01", "09:00:01", "1050", "2100").Replace(record))
			got := querySessionUsage(t, n, id)[0]
			if !got.Found || got.Agent != agent || len(got.Rows) != 2 {
				t.Fatalf("missing continuation: %+v", got)
			}
			for _, r := range got.Rows {
				if r.Model != "gpt-5.5" || r.Input != 170 || r.CacheRead != 800 || r.CacheWrite != 30 || r.Output != 50 {
					t.Fatalf("rollout: %+v", r)
				}
			}
		})
	}
}

func TestSessionUsageRuntimeAliases(t *testing.T) {
	n, home := testNode(t)
	proj := mkdir(t, filepath.Join(home, ".claude", "projects", "-work"))
	const thread = "019a0000-0000-7000-8000-000000012936"
	cwd := filepath.ToSlash(filepath.Join(home, "work"))
	writeUsageLines(t, filepath.Join(proj, usageSession+".jsonl"), `{"type":"user","cwd":"`+cwd+`"}`, usageReply("main", "base", `{"input_tokens":3}`))
	writeRollout(t, home, thread, cwd, time.Now(), time.Now(), `{"timestamp":"2026-11-12T08:00:01Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":3},"total_token_usage":{"total_tokens":3}}}}`)
	n.runtimes = newRuntimeRegistry()
	h := n.runtimes.add(nil)
	h.setTranscripts(map[string]string{"paseo-a1": usageSession, "deadbeef": usageSession, "../escape": usageSession, "bad-target": "../escape"})
	h.setCodexThreads(map[string]string{"paseo-c1": thread, "../codex": thread, "bad-thread": "../escape", "no-rollout": usageSession})
	n.runtimes.setSessions(h, []proto.Session{{SessionID: "paseo-a1"}, {SessionID: "deadbeef"}, {SessionID: "../escape"}, {SessionID: "bad-target"}, {SessionID: "paseo-c1"}})
	for id, agent := range map[wireids.SessionID]string{"paseo-a1": "claude", "deadbeef": "claude", "paseo-c1": "codex", thread: "codex"} {
		got := querySessionUsage(t, n, id)
		if len(got) != 1 || got[0].SessionID != id || !got[0].Found || got[0].Agent != agent || len(got[0].Rows) != 1 || got[0].Rows[0].Input != 3 {
			t.Errorf("%s usage: %+v", id, got)
		}
	}
	miss := func(ids ...wireids.SessionID) {
		t.Helper()
		if got := querySessionUsage(t, n, ids...); len(got) != len(ids) || slices.ContainsFunc(got, func(u proto.SessionUsage) bool { return u.Found }) {
			t.Errorf("expected misses for %v: %+v", ids, got)
		}
	}
	miss("../escape", "bad-target", "paseo-unknown", "../codex", "bad-thread", "no-rollout")
	n.sessionScope = &nodeSessionScope{dir: filepath.Join(home, "outside"), claude: filepath.Join(home, ".claude"), codex: n.codexHome()}
	miss("paseo-a1", "paseo-c1")
	n.sessionScope = nil
	n.setBlockedAgentDirs([]string{"~/work"})
	miss("paseo-a1", "deadbeef", "paseo-c1")
}

func TestSessionUsageScope(t *testing.T) {
	n, home := testNode(t)
	root := filepath.Join(home, ".claude")
	allowed := mkdir(t, filepath.Join(home, "allowed"))
	proj := filepath.Join(root, "projects", "-work")
	dir := mkdir(t, filepath.Join(proj, usageSession, "subagents"))
	writeUsageLines(t, filepath.Join(proj, usageSession+".jsonl"), `{"type":"user","cwd":"`+filepath.ToSlash(allowed)+`"}`, usageReply("one", "base", `{"input_tokens":3}`))
	writeUsageLines(t, filepath.Join(dir, "agent-hidden.jsonl"), `{"type":"user","cwd":"/outside"}`, usageReply("hidden", "hidden", `{"input_tokens":20}`))
	if got := querySessionUsage(t, n, usageSession)[0]; len(got.Rows) != 2 {
		t.Fatalf("before scope: %+v", got)
	}
	n.sessionScope = &nodeSessionScope{dir: allowed, claude: root, codex: filepath.Join(home, ".codex")}
	if got := querySessionUsage(t, n, usageSession)[0]; len(got.Rows) != 1 || got.Rows[0].Input != 3 {
		t.Fatalf("scope: %+v", got)
	}
}

func TestSessionUsageBlockedSubagent(t *testing.T) {
	n, home := testNode(t)
	root := filepath.Join(home, ".automation", "team")
	n.cdirs = &claudeDirs{known: []string{root}}
	proj := filepath.Join(root, "projects", "-work")
	dir := mkdir(t, filepath.Join(proj, usageSession, "subagents"))
	writeUsageLines(t, filepath.Join(proj, usageSession+".jsonl"), `{"type":"user","cwd":"`+filepath.ToSlash(filepath.Join(home, "work"))+`"}`, usageReply("main", "base", `{"input_tokens":3}`))
	child := filepath.Join(dir, "agent-hidden.jsonl")
	writeUsageLines(t, child, `{"type":"user","cwd":"`+filepath.ToSlash(filepath.Join(home, "private"))+`"}`, usageReply("child", "base", `{"input_tokens":20}`))
	if got := querySessionUsage(t, n, usageSession); len(got) != 1 || len(got[0].Rows) != 2 {
		t.Fatalf("before blocking config: %+v", got)
	}
	n.setBlockedClaudeDirs([]string{"~/.automation/*"})
	for _, stage := range []string{"cached", "known"} {
		if got := querySessionUsage(t, n, usageSession); len(got) != 1 || got[0].Found || len(got[0].Rows) != 0 {
			t.Errorf("%s path under blocked config: %+v", stage, got)
		}
		delete(n.pathsAt, usageSession)
	}
	n.setBlockedClaudeDirs(nil)
	checkUsageExclusions(t, n, usageSession, child)
}

func TestSessionUsageBlockedRolloutSegment(t *testing.T) {
	n, home := testNode(t)
	const id = "019a0000-0000-7000-8000-000000012938"
	dir := mkdir(t, filepath.Join(home, ".codex", "sessions", "2026", "11", "12"))
	write := func(path, cwd, tokens string) {
		t.Helper()
		writeUsageLines(t, path,
			`{"type":"session_meta","payload":{"id":"`+id+`","cwd":"`+filepath.ToSlash(filepath.Join(home, cwd))+`"}}`,
			`{"timestamp":"2026-11-12T08:00:01Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":`+tokens+`},"total_token_usage":{"total_tokens":`+tokens+`}}}}`)
	}
	old := filepath.Join(dir, "rollout-2026-11-12T08-00-00-"+id+".jsonl")
	write(old, "private", "20")
	write(filepath.Join(dir, "rollout-2026-11-12T09-00-00-"+id+"_"+usageSession+".jsonl"), "work", "3")
	checkUsageExclusions(t, n, id, old)
}

// Warm both files before changing the rules. Only excluding the main transcript is a definitive miss.
func checkUsageExclusions(t *testing.T, n *Node, id wireids.SessionID, extra string) {
	t.Helper()
	check := func(stage string, found bool, count int) {
		t.Helper()
		got := querySessionUsage(t, n, id)
		if len(got) != 1 || got[0].Found != found || len(got[0].Rows) != count ||
			(count == 1 && (got[0].Rows[0].Input != 3 || got[0].Rows[0].Subagent != "")) {
			t.Fatalf("%s: %+v", stage, got)
		}
	}
	check("both allowed", true, 2)
	n.setBlockedAgentDirs([]string{"~/private"})
	check("secondary blocked", true, 1)
	n.setBlockedAgentDirs([]string{"~/work"})
	check("main blocked", false, 0)
	n.setBlockedAgentDirs(nil)
	check("unblocked", true, 2)
	replaceWithDir := func(file string) {
		mustErr(t, os.Remove(file))
		mkdir(t, file)
	}
	replaceWithDir(extra)
	check("non-regular secondary", true, 1)
	replaceWithDir(n.transcriptPath(id.String()))
	check("non-regular primary", false, 0)
}

func TestSessionUsageRolloutReadFailure(t *testing.T) {
	n, home := testNode(t)
	const id = "019a0000-0000-7000-8000-000000012939"
	dir := mkdir(t, filepath.Join(home, ".codex", "sessions", "2026", "11", "12"))
	header := `{"type":"session_meta","payload":{"id":"` + id + `","cwd":"/work"}}`
	record := `{"timestamp":"2026-11-12T08:00:01Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":3},"total_token_usage":{"total_tokens":3}}}}`
	writeUsageLines(t, filepath.Join(dir, "rollout-2026-11-12T09-00-00-"+id+"_"+usageSession+".jsonl"), header, record)
	old := filepath.Join(dir, "rollout-2026-11-12T08-00-00-"+id+".jsonl.zst")
	valid := archivetest.Zstd(t, []byte(header+"\n"+record+"\n"))
	mustErr(t, os.WriteFile(old, append(valid, []byte("broken zstd frame")...), 0600))
	if got := querySessionUsage(t, n, id); len(got) != 0 {
		t.Fatalf("read failure should omit the snapshot: %+v", got)
	}
}
