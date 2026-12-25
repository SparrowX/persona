package desktop

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestDesktopEntryMalformedParentFieldsStayReadable(t *testing.T) {
	const (
		parent = "f0f0f0f0-0000-4000-8000-000000000001"
		odd    = "f0f0f0f0-0000-4000-8000-00000000000c"
		oddSp  = "f0f0f0f0-0000-4000-8000-00000000000d"
	)
	third := t.TempDir()
	oddForkPath := writeIndexEntryFixture(t, third, odd, odd, false, nil, `,"forkedFromSessionId":{"sessionId":"local_`+parent+`"}`)
	if e := readClaudeDesktopEntry(oddForkPath); e.Transcript != odd || e.Parent != "" {
		t.Errorf("entry with non-string forkedFromSessionId read as transcript %q, parent %q; want %q and none", e.Transcript, e.Parent, odd)
	}
	oddSpawnPath := writeIndexEntryFixture(t, third, oddSp, oddSp, false, nil, `,"spawnedFrom":"local_`+parent+`"`)
	if e := readClaudeDesktopEntry(oddSpawnPath); e.Transcript != oddSp || e.Parent != "" {
		t.Errorf("entry with non-object spawnedFrom read as transcript %q, parent %q; want %q and none", e.Transcript, e.Parent, oddSp)
	}
}

func TestDesktopSideForkAndScheduledTaskParents(t *testing.T) {
	const (
		parent   = "e1e1e1e1-0000-4000-8000-000000000001"
		side     = "e1e1e1e1-0000-4000-8000-000000000002"
		fork     = "e1e1e1e1-0000-4000-8000-000000000003"
		other    = "e1e1e1e1-0000-4000-8000-000000000004"
		both     = "e1e1e1e1-0000-4000-8000-000000000005"
		detached = "e1e1e1e1-0000-4000-8000-000000000006"
		loopA    = "e1e1e1e1-0000-4000-8000-000000000007"
		loopB    = "e1e1e1e1-0000-4000-8000-000000000008"
		self     = "e1e1e1e1-0000-4000-8000-000000000009"
		run1     = "e1e1e1e1-0000-4000-8000-00000000000a"
		run2     = "e1e1e1e1-0000-4000-8000-00000000000b"
		archived = "e1e1e1e1-0000-4000-8000-00000000000c"
	)
	third := t.TempDir()
	spawned := func(local string) string {
		return `,"spawnedFrom":{"sessionId":"local_` + local + `","sideSession":true}`
	}
	forked := func(local string) string {
		return `,"forkedFromSessionId":"local_` + local + `"`
	}
	task := func(name string, created int) string {
		return fmt.Sprintf(`,"scheduledTaskId":%q,"createdAt":%d`, name, created)
	}
	writeIndexEntryFixture(t, third, parent, parent, false, nil, "")
	writeIndexEntryFixture(t, third, side, side, false, nil, spawned(parent))
	writeIndexEntryFixture(t, third, fork, fork, false, nil, forked(parent))
	writeIndexEntryFixture(t, third, other, other, false, nil, "")
	writeIndexEntryFixture(t, third, both, both, false, nil, spawned(other)+forked(parent))
	writeIndexEntryFixture(t, third, detached, detached, false, nil, spawned(parent)+`,"lineageDetached":true`)
	writeIndexEntryFixture(t, third, loopA, loopA, false, nil, spawned(loopB))
	writeIndexEntryFixture(t, third, loopB, loopB, false, nil, spawned(loopA))
	writeIndexEntryFixture(t, third, self, self, false, nil, spawned(self))
	writeIndexEntryFixture(t, third, run1, run1, false, nil, task("daily", 100))
	writeIndexEntryFixture(t, third, run2, run2, false, nil, task("daily", 200))
	writeIndexEntryFixture(t, third, archived, archived, true, nil, task("daily", 300))

	idx := ReadIndexDirs([]string{third})
	ids := []string{parent, side, fork, other, both, detached, loopA, loopB, self, run1, run2}
	rows := make([]proto.Session, len(ids))
	for i, id := range ids {
		rows[i] = proto.Session{SessionID: id}
	}
	LinkSideSessions(rows, idx.Parents)

	want := map[string]string{
		parent: "", side: parent, fork: parent, other: "", both: other,
		detached: "", loopA: "", loopB: "", self: "", run1: run2, run2: "",
	}
	for _, s := range rows {
		if got := s.ParentAgentID(); got != want[s.SessionID] {
			t.Errorf("%s parent_agent_id = %q, want %q", s.SessionID, got, want[s.SessionID])
		}
	}
}

func TestDesktopSideParentFollowsNewestEntry(t *testing.T) {
	const (
		after  = "e2e2e2e2-0000-4000-8000-000000000001"
		late   = "e2e2e2e2-0000-4000-8000-000000000002"
		lateS  = "e2e2e2e2-0000-4000-8000-000000000003"
		tieOld = "e2e2e2e2-0000-4000-8000-000000000004"
		tie    = "e2e2e2e2-0000-4000-8000-000000000005"
		tieS   = "e2e2e2e2-0000-4000-8000-000000000006"
	)
	third := t.TempDir()
	entry := func(account, local, transcript string, prior []string, activity int64, extra string) string {
		t.Helper()
		p := writeIndexEntryFixture(t, third, local, transcript, false, prior, fmt.Sprintf(`,"lastActivityAt":%d%s`, activity, extra))
		to := filepath.Join(third, "claude-code-sessions", account, "org", filepath.Base(p))
		if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(p, to); err != nil {
			t.Fatal(err)
		}
		return to
	}
	from := func(local string) string {
		return `,"spawnedFrom":{"sessionId":"local_` + local + `","sideSession":true}`
	}
	const then, now = 1_700_000_000_000, 1_700_000_900_000

	entry("m", late, late, []string{after}, now, "")
	entry("z", late, after, nil, then, "")
	entry("m", lateS, lateS, nil, now, from(late))

	current := entry("m", tie, tie, []string{tieOld}, now, "")
	stale := entry("z", tie, tieOld, nil, now, "")
	entry("m", tieS, tieS, nil, now, from(tie))
	at := time.Now().Add(-time.Hour)
	if err := os.Chtimes(stale, at, at); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(current, at.Add(time.Minute), at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}

	idx := ReadIndexDirs([]string{third})
	if got := idx.Parents[lateS]; got != late {
		t.Fatalf("lateS parent = %q, want %q", got, late)
	}
	if got := idx.Parents[tieS]; got != tie {
		t.Fatalf("tieS parent = %q, want %q", got, tie)
	}
}
