package sessionusage

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/usagezst"
	"github.com/nwverse/persona/server/internal/node/usagezst/zsttest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/tokenuse"
	"github.com/nwverse/persona/server/internal/tokenuse/usageparse"
	usagemeterlocal "github.com/nwverse/persona/server/internal/usagemeter/local"
	"github.com/nwverse/persona/server/internal/wireids"
)

func usageReply(msg, model, usage string) string {
	return `{"type":"assistant","timestamp":"2026-11-12T08:00:01Z","message":{"model":"` + model + `","id":"` + msg +
		`","content":[{"type":"text","text":"working"}],"usage":` + usage + `}}`
}

func writeUsageLines(t *testing.T, path string, lines ...string) {
	t.Helper()
	zsttest.WriteLocalUsageFile(t, path, strings.Join(lines, "\n"))
}

func appendRecord(t *testing.T, path, data string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(data); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSessionUsageIncrementalAndConcurrent(t *testing.T) {
	var cache File
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	read := func() proto.SessionUsage {
		t.Helper()
		p := proto.SessionUsageParams{SessionIDs: []wireids.SessionID{"one"}}
		out, err := Collect(t.Context(), p, func(id string, s *Session) error {
			rows, err := cache.Read(t.Context(), path, usageparse.ClaudeParser)
			if err == nil {
				s.Add(tokenuse.Claude, "", rows)
			}
			return err
		})
		if err != nil || len(out) != 1 {
			t.Errorf("session read: %+v, %v", out, err)
			return proto.SessionUsage{}
		}
		return out[0]
	}
	writeUsageLines(t, path, usageReply("one", "model", `{"input_tokens":1}`))
	before := read()
	long := strings.Replace(usageReply("one", "model", `{"input_tokens":1,"output_tokens":4}`), "working", strings.Repeat("x", 1100000), 1)
	appendRecord(t, path, long)
	if got := read(); len(got.Rows) != 1 || got.Rows[0].Output != 0 {
		t.Fatalf("incomplete: %+v", got)
	}
	appendRecord(t, path, "\n")
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			got := read()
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
	if got := read(); len(got.Rows) != 1 || got.Rows[0].Input != 9 || got.Rows[0].Output != 0 {
		t.Fatalf("replacement: %+v", got)
	}
}

func TestSessionUsageRolloutThreadRecovery(t *testing.T) {
	const id = "019a0000-0000-7000-8000-000000012936"
	const other = "019a0000-0000-7000-8000-000000012937"
	dir := filepath.Join(t.TempDir(), "sessions", "2026", "11", "12")
	main := filepath.Join(dir, "rollout-2026-11-12T09-00-00-"+id+"_"+other+".jsonl")
	old := filepath.Join(dir, "rollout-2026-11-12T08-00-00-"+id+"_019a0000-0000-7000-8000-000000012938.jsonl")
	start := time.Date(2026, 11, 12, 8, 0, 0, 0, time.UTC)
	write := func(path, thread string, at time.Time, tokens int64) {
		t.Helper()
		writeUsageLines(t, path, `{"type":"session_meta","payload":{"id":"`+thread+`"}}`,
			zsttest.TokenCountLine(at, tokens, tokens, 0, 0))
	}
	// Neither continuation can fall back to the thread ID from its filename.
	threadID := func(_, path string) string {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		line, _, _ := bytes.Cut(data, []byte("\n"))
		header, _ := usagemeterlocal.ParseRolloutHeader(line)
		return header.ID
	}
	files := map[string]*File{main: {}, old: {}}
	var blocked string
	reader := NewReader(func(path string) *File { return files[path] },
		func(_, path string) bool { return path == blocked }, func(_, _ string) bool { return true }, threadID)
	read := func() []proto.SessionUsage {
		t.Helper()
		p := proto.SessionUsageParams{SessionIDs: []wireids.SessionID{id}}
		out, err := Collect(t.Context(), p, func(_ string, s *Session) error {
			return reader.Rollout(t.Context(), s, main, "")
		})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	write(old, id, start, 20)
	writeUsageLines(t, main, `{"type":"session_meta",`)
	if got := read(); len(got) != 0 {
		t.Errorf("unknown primary thread must not clear a snapshot: %+v", got)
	}
	blocked = main
	if got := read(); len(got) != 1 || got[0].Found {
		t.Fatalf("blocked primary: %+v", got)
	}
	blocked = ""
	write(main, id, start.Add(time.Hour), 3)
	writeUsageLines(t, old, `{"type":"session_meta",`)
	if got := read(); len(got) != 0 {
		t.Errorf("unknown secondary thread must not publish a partial snapshot: %+v", got)
	}
	blocked = old
	if got := read(); len(got) != 1 || !got[0].Found || len(got[0].Rows) != 1 || got[0].Rows[0].Input != 3 {
		t.Fatalf("blocked secondary: %+v", got)
	}
	blocked = ""
	write(old, id, start, 20)
	if got := read(); len(got) != 1 || !got[0].Found || len(got[0].Rows) != 2 || got[0].Rows[0].Input+got[0].Rows[1].Input != 23 {
		t.Fatalf("after header recovery: %+v", got)
	}
	write(old, other, start, 20)
	if got := read(); len(got) != 1 || !got[0].Found || len(got[0].Rows) != 1 || got[0].Rows[0].Input != 3 {
		t.Fatalf("different thread: %+v", got)
	}
}

func TestSessionUsageCorruptArchive(t *testing.T) {
	var cache File
	parser := func() tokenuse.Parser { return usageparse.CodexParser(tokenuse.Codex) }
	path := filepath.Join(t.TempDir(), "rollout.jsonl.zst")
	record := `{"timestamp":"2026-11-12T08:00:01Z","type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":10},"total_token_usage":{"total_tokens":10}}}}` + "\n"
	valid := zsttest.Encode(t, record)
	if err := os.WriteFile(path, append(valid, []byte("broken zstd frame")...), 0600); err != nil {
		t.Fatal(err)
	}
	if rows, err := cache.Read(t.Context(), path, parser); err == nil {
		t.Fatalf("published a partial archive: %+v", rows)
	}
	if err := os.WriteFile(path, valid, 0600); err != nil {
		t.Fatal(err)
	}
	if rows, err := cache.Read(t.Context(), path, parser); err != nil || len(rows) != 1 || rows[0].Input != 10 {
		t.Fatalf("after recovery: %+v, %v", rows, err)
	}
}

func TestSessionUsageRolloutLimit(t *testing.T) {
	t.Cleanup(usagezst.SetLimitsForTest(1, 1, 0))
	path := filepath.Join(t.TempDir(), "rollout.jsonl.zst")
	data := zsttest.Encode(t, strings.Repeat("{}\n", 500))
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	var cache File
	if rows, err := cache.Read(t.Context(), path, func() tokenuse.Parser { return usageparse.CodexParser(tokenuse.Codex) }); !errors.Is(err, usagezst.ErrLimitExceeded) || rows != nil {
		t.Fatalf("published a truncated archive: %+v, %v", rows, err)
	}
}

func TestSessionUsageRewriteAfterUnchangedHeader(t *testing.T) {
	var cache File
	file := filepath.Join(t.TempDir(), "session.jsonl")
	header := strings.Repeat("h", 512)
	writeUsageLines(t, file, header, usageReply("old", "model", `{"input_tokens":13}`))
	if r, err := cache.Read(t.Context(), file, usageparse.ClaudeParser); err != nil || len(r) != 1 || r[0].Input != 13 {
		t.Fatalf("initial: %+v, %v", r, err)
	}
	// Same inode, larger file, same prefix. Resuming at the old offset would keep the superseded request.
	writeUsageLines(t, file, header, usageReply("new", "model", `{"input_tokens":42}`), usageReply("end", "model", `{"output_tokens":3}`))
	got, err := cache.Read(t.Context(), file, usageparse.ClaudeParser)
	if err != nil || len(got) != 2 || got[0].Input != 42 || got[1].Output != 3 {
		t.Fatalf("rewrite: %+v, %v", got, err)
	}
}

func TestSessionUsageLimit(t *testing.T) {
	p := proto.SessionUsageParams{SessionIDs: make([]wireids.SessionID, proto.SessionUsageLimit+1)}
	if _, err := Collect(t.Context(), p, nil); err == nil {
		t.Fatal("oversized batch silently truncated")
	}
}

func TestSessionUsagePartialReadNeverReplacesASnapshot(t *testing.T) {
	p := proto.SessionUsageParams{SessionIDs: []wireids.SessionID{"failed", "missing", "empty", "failed"}}
	visits := 0
	out, err := Collect(t.Context(), p, func(id string, s *Session) error {
		visits++
		switch id {
		case "failed":
			s.Add(tokenuse.Claude, "", []proto.SessionUsageRow{{ID: "parent"}})
			return os.ErrPermission
		case "empty":
			s.Add(tokenuse.Claude, "", nil)
		}
		return nil
	})
	if err != nil || visits != 3 || len(out) != 2 || out[0].SessionID != "missing" || out[0].Found ||
		out[1].SessionID != "empty" || !out[1].Found || len(out[1].Rows) != 0 {
		t.Fatalf("visits=%d, sessions=%+v, err=%v", visits, out, err)
	}
}

func TestClaudeRootKeepsBothSpellings(t *testing.T) {
	root := filepath.Join(t.TempDir(), "profile")
	path := filepath.Join(root, "projects", "-work", "a.jsonl")
	real := filepath.Join(t.TempDir(), "automation")
	dir, resolved := ClaudeRoot(path, func(dir string) (string, error) {
		if dir != root {
			t.Fatalf("resolving %q instead of config root %q", dir, root)
		}
		return real, nil
	})
	if dir != root || resolved != real {
		t.Fatalf("config root: %q, resolved: %q", dir, resolved)
	}
}

func TestSubagentsDirOf(t *testing.T) {
	for path, want := range map[string]string{
		"/h/.claude/projects/-w/s1.jsonl":                    "/h/.claude/projects/-w/s1/subagents",
		"/h/.claude/projects/-w/s1/subagents/agent-a1.jsonl": "/h/.claude/projects/-w/s1/subagents",
		"/h/.codex/sessions/2026/11/12/rollout-2026-x.jsonl": "",
		"/h/somewhere/history.json":                          "",
	} {
		if got := SubagentsDirOf(path); got != want {
			t.Errorf("%s: %q, want %q", path, got, want)
		}
	}
	for id, ok := range map[string]bool{"a1b2": true, "areview-77550c8cb6361a57": true, "": false, "../x": false, "a/b": false} {
		if AgentFileID(id) != ok {
			t.Errorf("AgentFileID(%q) = %v", id, !ok)
		}
	}
}
