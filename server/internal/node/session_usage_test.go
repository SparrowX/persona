package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const usageSession = "aaaaaaaa-0000-0000-0000-000000012936"

func querySessionUsage(t *testing.T, n *Node, ids ...wireids.SessionID) []proto.SessionUsage {
	t.Helper()
	raw, err := json.Marshal(proto.SessionUsageParams{SessionIDs: ids})
	if err != nil {
		t.Fatal(err)
	}
	out, err, handled := nodeMethods.answer(n, t.Context(), proto.MethodSessionUsage, raw)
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
	if err := os.MkdirAll(filepath.Join(dir, "workflows", "run"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(proj, usageSession+".jsonl")
	first := usageReply("shared", "opus", `{"input_tokens":3,"output_tokens":1,"cache_read_input_tokens":10,"cache_creation_input_tokens":8,"cache_creation":{"ephemeral_1h_input_tokens":5},"speed":"fast"}`)
	last := usageReply("shared", "opus", `{"input_tokens":3,"output_tokens":7,"speed":"fast"}`)
	writeUsageLines(t, path, usagePrompt, first, last, usageReply("second", "other", `{"input_tokens":5}`), first)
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
	n, home := testNode(t)
	const id = "019a0000-0000-7000-8000-000000012936"
	base := filepath.Join(home, ".codex")
	active, archive := filepath.Join(base, "sessions", "2026", "11", "12"), filepath.Join(base, "archived_sessions")
	for _, d := range []string{active, archive} {
		if err := os.MkdirAll(d, 0700); err != nil {
			t.Fatal(err)
		}
	}
	header := `{"timestamp":"2026-11-12T08:00:00Z","type":"session_meta","payload":{"id":"` + id + `","cwd":"/work"}}`
	turn := `{"type":"turn_context","payload":{"model":"gpt-5.5"}}`
	record := `{"timestamp":"2026-11-12T08:00:01Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":1000,"cached_input_tokens":800,"cache_write_input_tokens":30,"output_tokens":50,"reasoning_output_tokens":20},"total_token_usage":{"total_tokens":1050}}}}`
	writeUsageLines(t, filepath.Join(archive, "rollout-2026-11-12T08-00-00-"+id+".jsonl"), header, turn, record, record)
	writeUsageLines(t, filepath.Join(active, "rollout-2026-11-12T09-00-00-"+id+"_"+usageSession+".jsonl"), header, turn, record, strings.NewReplacer("08:00:01", "09:00:01", "1050", "2100").Replace(record))
	got := querySessionUsage(t, n, id)[0]
	if got.Agent != "codex" || len(got.Rows) != 2 {
		t.Fatalf("missing continuation: %+v", got)
	}
	for _, r := range got.Rows {
		if r.Model != "gpt-5.5" || r.Input != 170 || r.CacheRead != 800 || r.CacheWrite != 30 || r.Output != 50 {
			t.Fatalf("rollout: %+v", r)
		}
	}
}

func TestSessionUsageIncrementalAndConcurrent(t *testing.T) {
	n, home := testNode(t)
	dir := filepath.Join(home, ".claude", "projects", "-work")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, usageSession+".jsonl")
	writeUsageLines(t, path, usagePrompt, usageReply("one", "model", `{"input_tokens":1}`))
	before := querySessionUsage(t, n, usageSession)[0]
	long := strings.Replace(usageReply("one", "model", `{"input_tokens":1,"output_tokens":4}`), "working", strings.Repeat("x", 1100000), 1)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(long); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if got := querySessionUsage(t, n, usageSession)[0]; len(got.Rows) != 1 || got.Rows[0].Output != 0 {
		t.Fatalf("incomplete: %+v", got)
	}
	appendUsageLines(t, path, "")
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			got := querySessionUsage(t, n, usageSession)[0]
			if len(got.Rows) != 1 || got.Rows[0].Output != 4 {
				t.Errorf("after append: %+v", got)
			}
		})
	}
	wg.Wait()
	if before.Rows[0].Output != 0 {
		t.Fatal("snapshot changed in place")
	}
	other := filepath.Join(dir, "replacement")
	writeUsageLines(t, other, usageReply("new", "model", `{"input_tokens":9}`), strings.Repeat("x", 1200000))
	if err := os.Rename(other, path); err != nil {
		t.Fatal(err)
	}
	if got := querySessionUsage(t, n, usageSession)[0]; len(got.Rows) != 1 || got.Rows[0].Input != 9 || got.Rows[0].Output != 0 {
		t.Fatalf("replacement: %+v", got)
	}
}

func TestSessionUsageScopeAndLimit(t *testing.T) {
	n, home := testNode(t)
	root := filepath.Join(home, ".claude")
	allowed := filepath.Join(home, "allowed")
	proj := filepath.Join(root, "projects", "-work")
	dir := filepath.Join(proj, usageSession, "subagents")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(allowed, 0700); err != nil {
		t.Fatal(err)
	}
	writeUsageLines(t, filepath.Join(proj, usageSession+".jsonl"), `{"type":"user","cwd":"`+filepath.ToSlash(allowed)+`"}`, usageReply("one", "base", `{"input_tokens":3}`))
	writeUsageLines(t, filepath.Join(dir, "agent-hidden.jsonl"), `{"type":"user","cwd":"/outside"}`, usageReply("hidden", "hidden", `{"input_tokens":20}`))
	if got := querySessionUsage(t, n, usageSession)[0]; len(got.Rows) != 2 {
		t.Fatalf("before scope: %+v", got)
	}
	n.sessionScope = &nodeSessionScope{dir: allowed, claude: root, codex: filepath.Join(home, ".codex")}
	if got := querySessionUsage(t, n, usageSession)[0]; len(got.Rows) != 1 || got.Rows[0].Input != 3 {
		t.Fatalf("scope: %+v", got)
	}
	_, err := n.sessionUsage(t.Context(), proto.SessionUsageParams{SessionIDs: make([]wireids.SessionID, proto.SessionUsageLimit+1)})
	if err == nil {
		t.Fatal("oversized batch silently truncated")
	}
}

func TestSessionUsageCorruptArchive(t *testing.T) {
	var cache sessionUsageFiles
	path := filepath.Join(t.TempDir(), "rollout.jsonl.zst")
	record := `{"timestamp":"2026-11-12T08:00:01Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":10},"total_token_usage":{"total_tokens":10}}}}` + "\n"
	valid := encodeZst(t, record)
	if err := os.WriteFile(path, append(valid, []byte("broken zstd frame")...), 0600); err != nil {
		t.Fatal(err)
	}
	if rows, err := cache.read(t.Context(), path, codexUsage{name: "codex"}); err == nil {
		t.Fatalf("published a partial archive: %+v", rows)
	}
	if err := os.WriteFile(path, valid, 0600); err != nil {
		t.Fatal(err)
	}
	if rows, err := cache.read(t.Context(), path, codexUsage{name: "codex"}); err != nil || len(rows) != 1 || rows[0].Input != 10 {
		t.Fatalf("after recovery: %+v, %v", rows, err)
	}
}

func TestSessionUsageCompatibleRollout(t *testing.T) {
	n, _ := testNode(t)
	const id = "019a0000-0000-7000-8000-000000012937"
	dir := filepath.Join(n.traexHome(), "sessions", "2026", "11", "12")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "rollout-2026-11-12T08-00-00-"+id+".jsonl")
	writeUsageLines(t, path, `{"timestamp":"2026-11-12T08:00:00Z","type":"session_meta","payload":{"id":"`+id+`","cwd":"/work"}}`,
		`{"timestamp":"2026-11-12T08:00:01Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":9},"total_token_usage":{"total_tokens":9}}}}`)
	got := querySessionUsage(t, n, id)[0]
	if !got.Found || got.Agent != "traex" || len(got.Rows) != 1 || got.Rows[0].Input != 9 {
		t.Fatalf("compatible CLI: %+v", got)
	}
}

func TestSessionUsageRewriteAfterUnchangedHeader(t *testing.T) {
	var cache sessionUsageFiles
	file := filepath.Join(t.TempDir(), "session.jsonl")
	header := strings.Repeat("h", 512)
	writeUsageLines(t, file, header, usageReply("old", "model", `{"input_tokens":13}`))
	if r, err := cache.read(t.Context(), file, claudeUsage{}); err != nil || len(r) != 1 || r[0].Input != 13 {
		t.Fatalf("initial: %+v, %v", r, err)
	}
	// Same inode, larger file, same prefix. Resuming at the old offset would keep the superseded request.
	writeUsageLines(t, file, header, usageReply("new", "model", `{"input_tokens":42}`), usageReply("end", "model", `{"output_tokens":3}`))
	got, err := cache.read(t.Context(), file, claudeUsage{})
	if err != nil || len(got) != 2 || got[0].Input != 42 || got[1].Output != 3 {
		t.Fatalf("rewrite: %+v, %v", got, err)
	}
}
