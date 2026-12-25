package node

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/usageledger"
	"github.com/nwverse/persona/server/internal/tokenuse"
)

func piReply(ts time.Time, id, model string, in, out, read int) string {
	return fmt.Sprintf(`{"type":"message","id":%q,"parentId":null,"timestamp":%q,"message":{"role":"assistant","model":%q,"provider":"p",`+
		`"content":[],"usage":{"input":%d,"output":%d,"cacheRead":%d,"cacheWrite":0,"totalTokens":%d}}}`+"\n",
		id, ts.Format("2006-01-02T15:04:05.000Z07:00"), model, in, out, read, in+out+read)
}

// pi's and omp's sessions under their agent directories are metered as their agents, under their sessions' launchers;
// a fork's copy of a request (the same entry id and time) is counted once.
func TestUsageMeterPiAndOmp(t *testing.T) {
	t.Setenv("PI_CODING_AGENT_DIR", "")
	n, home := testNode(t)
	now := time.Now().UTC().Truncate(time.Minute).Add(30 * time.Second)
	pi := filepath.Join(home, ".pi", "agent", "sessions", "--w--")
	omp := filepath.Join(home, ".omp", "agent", "sessions", "-w-app")
	files := map[string]string{
		filepath.Join(pi, "2026-11-17T08-00-00-000Z_0f1e2d3c.jsonl"): `{"type":"session","version":3,"id":"0f1e2d3c","timestamp":"2026-11-17T08:00:00.000Z","cwd":"/w"}` + "\n" +
			piReply(now, "a1", "model-a", 3, 40, 500),
		filepath.Join(pi, "2026-11-17T09-00-00-000Z_4b5a6978.jsonl"): piReply(now, "a1", "model-a", 3, 40, 500) + // the fork's copy
			piReply(now, "a2", "model-a", 1, 2, 0),
		filepath.Join(omp, "2026-11-17T08-00-00-000Z_019a7c00-0000-7000-8000-000000000001.jsonl"): piReply(now, "b1", "model-b", 5, 6, 7),
	}
	for p, body := range files {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	m := usageledger.NewLiveMeter()
	sessions := map[string]bool{}
	m.LauncherOf = func(s string) string { sessions[s] = true; return "l" }
	cutoff := now.Add(-time.Hour)
	listed := 0
	for _, f := range n.usageFiles(cutoff) {
		listed++
		m.Scan(f, cutoff)
	}
	if listed != 3 {
		t.Fatalf("listed %d files, want pi's two and omp's one", listed)
	}
	minute := now.Unix() / 60 * 60
	if b := m.Buckets[usageledger.Key{Minute: minute, Model: "model-a", Launcher: "l", Agent: tokenuse.Pi, Dir: ""}]; b == nil || b.Requests != 2 || b.Output != 42 || b.CacheRead != 500 {
		t.Fatalf("pi = %+v, want a1 once and a2", b)
	}
	if b := m.Buckets[usageledger.Key{Minute: minute, Model: "model-b", Launcher: "l", Agent: tokenuse.Omp, Dir: ""}]; b == nil || b.Requests != 1 || b.Input != 5 {
		t.Fatalf("omp = %+v", b)
	}
	for _, s := range []string{"0f1e2d3c", "4b5a6978", "019a7c00-0000-7000-8000-000000000001"} {
		if !sessions[s] {
			t.Errorf("launcher not asked for session %s (asked %v)", s, sessions)
		}
	}
}

// Codex (#10002): every segment of a continued thread is read, under the thread's session (the session list follows
// its newest file); a rollout older than the session list's two weeks is read when the backfill reaches back to it.
func TestUsageCodexSegmentsAndOldRollouts(t *testing.T) {
	n, home := testNode(t)
	now := time.Now().UTC().Truncate(time.Minute).Add(30 * time.Second)
	const thread = "0199a213-81c0-7800-8aa1-0000000000aa"
	const segment = "0199a213-81c0-7800-8aa1-0000000000bb"
	count := func(at time.Time, total, in, out int) string {
		return fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"total_tokens":%d},`+
			`"last_token_usage":{"input_tokens":%d,"cached_input_tokens":0,"output_tokens":%d}}}}`, at.Format(time.RFC3339Nano), total, in, out)
	}
	day := filepath.Join(home, ".codex", "sessions", now.Format("2006"), now.Format("01"), now.Format("02"))
	meta := `{"timestamp":"` + now.Format(time.RFC3339) + `","type":"session_meta","payload":{"id":"` + thread + `"}}`
	write := func(p string, at time.Time, lines ...string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(day, "rollout-2026-11-17T08-00-00-"+thread+".jsonl"), now.Add(-time.Minute), meta, count(now, 100, 60, 40))
	write(filepath.Join(day, "rollout-2026-11-17T09-00-00-"+thread+"_"+segment+".jsonl"), now, meta, count(now, 150, 30, 20))
	oldAt := now.Add(-40 * 24 * time.Hour)
	old := filepath.Join(home, ".codex", "sessions", oldAt.Format("2006"), oldAt.Format("01"), oldAt.Format("02"),
		"rollout-2026-10-08T08-00-00-0199a213-81c0-7800-8aa1-0000000000cc.jsonl")
	write(old, oldAt, `{"timestamp":"`+oldAt.Format(time.RFC3339)+`","type":"session_meta","payload":{"id":"0199a213-81c0-7800-8aa1-0000000000cc"}}`,
		count(oldAt, 9, 4, 5))

	m := usageledger.NewLiveMeter()
	sessions := map[string]bool{}
	m.LauncherOf = func(s string) string { sessions[s] = true; return "codex" }
	cutoff := now.Add(-usageledger.Window)
	listed := map[string]bool{}
	for _, f := range n.usageFiles(cutoff) {
		listed[filepath.Base(f.Path)] = true
		m.Scan(f, cutoff)
	}
	if len(listed) != 2 || listed[filepath.Base(old)] {
		t.Fatalf("listed %v, want the thread's two segments", listed)
	}
	if b := m.Buckets[usageledger.Key{Minute: now.Unix() / 60 * 60, Model: "codex", Launcher: "codex", Agent: tokenuse.Codex, Dir: ""}]; b == nil || b.Requests != 2 || b.Output != 60 {
		t.Fatalf("bucket = %+v, want both segments' requests", b)
	}
	if len(sessions) != 1 || !sessions[thread] {
		t.Fatalf("sessions asked %v, want the thread", sessions)
	}
	found := false
	for _, f := range n.usageFiles(now.Add(-60 * 24 * time.Hour)) {
		found = found || f.Path == old
	}
	if !found {
		t.Fatal("a backfill reaching back 60 days does not read a rollout written 40 days ago")
	}
}
