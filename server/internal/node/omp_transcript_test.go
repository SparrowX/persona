package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
)

// writeOmpTranscript writes an omp session file with the title/session headers and the given JSONL entry lines,
// setting the file mtime to mod. All content is synthetic.
func writeOmpTranscript(t *testing.T, sessionsDir, dir, id string, mod time.Time, entries []string) string {
	t.Helper()
	d := filepath.Join(sessionsDir, dir)
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	q := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	body := `{"type":"title","v":1,"title":"synthetic session"}` + "\n" +
		`{"type":"session","version":3,"id":"` + id + `","cwd":` + q("/synthetic/work") + `,"title":"synthetic session"}` + "\n" +
		strings.Join(entries, "\n") + "\n"
	p := filepath.Join(d, "2026-01-01T00-00-00-000Z_"+id+".jsonl")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, mod, mod); err != nil {
		t.Fatal(err)
	}
	return p
}

// Pure JSONL transcript mapping, timestamp fallback and DiskItemsPage paging tests live in
// server/internal/node/agentexec/light/transcript_test.go. The tests below cover Node RPC dispatch.

// A session older than the recent 7-day / 80-row scan is still resolved through the uncapped catalog and served
// over the real session.items RPC dispatch (the ompStopped gate uses the full index for read calls).
func TestOmpOldStoppedSessionReachableViaRPC(t *testing.T) {
	t.Setenv("PI_CODING_AGENT_DIR", "")
	n, _, home := herdrNode(t)
	sessions := ompSessionsDir(home)
	oldMod := time.Now().Add(-30 * 24 * time.Hour)
	oldID := "01a10000-0000-7000-8000-000000000073"
	writeOmpTranscript(t, sessions, "-w-old", oldID, oldMod, []string{
		`{"type":"message","timestamp":"2026-05-01T10:00:00Z","message":{"role":"user","content":[{"type":"text","text":"synthetic old prompt"}]}}`,
	})
	// The recent scan must not list the 30-day-old file.
	for _, d := range n.ompSessions() {
		if d.ID == oldID {
			t.Fatal("the old session leaked into the bounded recent scan")
		}
	}
	if _, ok := n.ompSession(oldID); ok {
		t.Fatal("ompSession (recent lookup) found the aged-out session")
	}
	if _, ok := n.ompDiskAny(oldID); !ok {
		t.Fatal("the uncapped catalog did not resolve the old session")
	}
	res, err := request(t, n, "session.items", map[string]any{"session_id": oldID, "after_seq": 0})
	if err != nil {
		t.Fatalf("RPC session.items for old omp session: %v", err)
	}
	items, _ := res["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("old session items: %v", res["items"])
	}
	first := items[0].(map[string]any)
	if first["text"] != "synthetic old prompt" || first["ts"] != "2026-05-01T10:00:00Z" {
		t.Fatalf("old session item wrong: %+v", first)
	}
	// Single positional item lookup over session.item exercises ompDiskItem on the RPC route.
	itemRes, err := request(t, n, "session.item", map[string]any{"session_id": oldID, "item_id": first["id"]})
	if err != nil || itemRes["id"] != first["id"] {
		t.Fatalf("RPC session.item %v: %+v err=%v", first["id"], itemRes, err)
	}
}

// sessions.history lists the uncapped omp catalog with the real mtime as ActiveAt and reports the omp source
// honored and complete; the window filters by that time.
func TestOmpHistoryViaSessionsHistory(t *testing.T) {
	t.Setenv("PI_CODING_AGENT_DIR", "")
	n, _, home := herdrNode(t)
	sessions := ompSessionsDir(home)
	now := time.Now()
	recentID := "01a10000-0000-7000-8000-000000000074"
	oldID := "01a10000-0000-7000-8000-000000000075"
	writeOmpTranscript(t, sessions, "-w-hist-recent", recentID, now.Add(-time.Minute), nil)
	oldMod := now.Add(-40 * 24 * time.Hour)
	writeOmpTranscript(t, sessions, "-w-hist-old", oldID, oldMod, nil)

	since90 := now.Add(-90 * 24 * time.Hour).Format(time.RFC3339Nano)
	ans := historyCall(t, n, map[string]any{"since": since90, "limit": 200})
	rows := map[string]historywire.Row{}
	for _, r := range ans.Rows {
		rows[r.Session.SessionID] = r
	}
	recent, ok := rows[recentID]
	if !ok || recent.Session.Agent != ompAgent || recent.Source != historySourceOmp {
		t.Fatalf("recent omp row missing or mislabeled: %+v ok=%v", recent, ok)
	}
	old, ok := rows[oldID]
	if !ok {
		t.Fatal("the 40-day-old omp session is absent from sessions.history (7-day cap regressed)")
	}
	if old.Session.Agent != ompAgent || old.Source != historySourceOmp || !old.ActiveAt.Equal(oldMod) {
		t.Fatalf("old omp row wrong: %+v", old)
	}
	var state *historywire.SourceState
	for i := range ans.Sources {
		if ans.Sources[i].Source == historySourceOmp {
			state = &ans.Sources[i]
		}
	}
	if state == nil || !state.Honored || !state.Complete {
		t.Fatalf("omp source state not honored/complete: %+v", state)
	}

	// A one-day window excludes the 40-day-old session by its real active time.
	since1 := now.Add(-24 * time.Hour).Format(time.RFC3339Nano)
	ans2 := historyCall(t, n, map[string]any{"since": since1, "limit": 200})
	for _, r := range ans2.Rows {
		if r.Session.SessionID == oldID {
			t.Fatal("old omp session inside a 1-day window")
		}
	}
}
