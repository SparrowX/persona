package desktop

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDesktopAssociationBounds(t *testing.T) {
	t.Run("transcripts per entry", func(t *testing.T) {
		e := claudeDesktopEntry{Transcript: "a6730000-0000-4000-8000-000000000001"}
		for i := 0; i < maxDesktopAssociationTranscripts+10; i++ {
			e.Prior = append(e.Prior, fmt.Sprintf("a6730000-0000-4000-8000-%012d", i+2))
		}
		e.Prior = append(e.Prior, "not-a-transcript", e.Transcript)
		got := desktopAssociationTranscripts(e)
		if len(got) != maxDesktopAssociationTranscripts || got[0] != e.Transcript {
			t.Fatalf("retained transcripts=%d, first=%q; want %d with current first", len(got), got[0], maxDesktopAssociationTranscripts)
		}
		seen := map[string]bool{}
		for _, id := range got {
			if seen[id] || !validID(id) {
				t.Fatalf("invalid or duplicate retained id %q", id)
			}
			seen[id] = true
		}
	})

	t.Run("entries", func(t *testing.T) {
		claudeDesktopFiles.Lock()
		oldAssociations, oldClock := claudeDesktopFiles.Associations, claudeDesktopFiles.AssociationClock
		claudeDesktopFiles.Associations, claudeDesktopFiles.AssociationClock = map[string]*claudeDesktopAssociation{}, 0
		claudeDesktopFiles.Unlock()
		t.Cleanup(func() {
			claudeDesktopFiles.Lock()
			claudeDesktopFiles.Associations, claudeDesktopFiles.AssociationClock = oldAssociations, oldClock
			claudeDesktopFiles.Unlock()
		})
		third := t.TempDir()
		restore := OverrideDirsForTest(func(string) []string { return []string{third} })
		t.Cleanup(restore)
		localID := func(i int) string { return fmt.Sprintf("96730000-0000-4000-8000-%012d", i) }
		for i := 0; i <= maxDesktopAssociations; i++ {
			transcript := fmt.Sprintf("96731000-0000-4000-8000-%012d", i)
			writeIndexEntryFixture(t, third, localID(i), transcript, false, nil, "")
		}
		ReadIndex("")
		claudeDesktopFiles.Lock()
		defer claudeDesktopFiles.Unlock()
		if got := len(claudeDesktopFiles.Associations); got != maxDesktopAssociations {
			t.Fatalf("retained entries=%d, want bound %d", got, maxDesktopAssociations)
		}
		indexDir := filepath.Join(third, "claude-code-sessions", "account", "org")
		if _, ok := claudeDesktopFiles.Associations[filepath.Join(indexDir, "deleted_"+localID(0))]; ok {
			t.Fatal("the oldest association was not evicted")
		}
		if _, ok := claudeDesktopFiles.Associations[filepath.Join(indexDir, "deleted_"+localID(maxDesktopAssociations))]; !ok {
			t.Fatal("the newest association was evicted")
		}
	})
}

// TestReadIndexDirsDeletedAssociationLifecycle exercises the pure catalog
// association rules: observing an entry before removal allows a local-only
// tombstone to mark current and prior transcripts gone, readable/unreadable
// overrides win while present, and removing the tombstone retires the cache entry.
func TestReadIndexDirsDeletedAssociationLifecycle(t *testing.T) {
	const (
		current = "86730000-0000-4000-8000-000000000201"
		prior   = "86730000-0000-4000-8000-000000000202"
		other   = "86730000-0000-4000-8000-000000000203"
		local   = "86730000-0000-4000-8000-000000000301"
	)
	third := t.TempDir()
	entry := writeIndexEntryFixture(t, third, local, current, false, []string{prior}, "")
	before := ReadIndexDirs([]string{third})
	if before.Entries != 1 || !before.Listed(current) || before.Gone(current, time.Now().Add(-time.Hour)) {
		t.Fatalf("before delete: entries=%d listed=%v", before.Entries, before.Listed(current))
	}

	if err := os.Remove(entry); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(filepath.Dir(entry), "deleted_"+local)
	if err := os.WriteFile(marker, []byte("1794736695195"), 0o600); err != nil {
		t.Fatal(err)
	}
	for pass := 0; pass < 3; pass++ {
		x := ReadIndexDirs([]string{third})
		if x.Entries != 0 || !x.Deleted[local] || x.Deleted[current] || x.Deleted[prior] {
			t.Fatalf("pass %d: entries=%d deleted=%v", pass+1, x.Entries, x.Deleted)
		}
		if !x.DeletedFromEntry[current] || !x.DeletedFromEntry[prior] || x.DeletedFromEntry[other] {
			t.Fatalf("pass %d: deletedFromEntry=%v", pass+1, x.DeletedFromEntry)
		}
		if !x.Gone(current, time.Now()) || !x.Gone(prior, time.Now()) || x.Gone(other, time.Now().Add(-time.Hour)) {
			t.Fatalf("pass %d: unexpected Gone verdict", pass+1)
		}
	}

	// A readable entry naming current overrides the retained association.
	override := writeIndexEntryFixture(t, third, "override", current, false, nil, "")
	if x := ReadIndexDirs([]string{third}); x.Gone(current, time.Now()) || !x.Gone(prior, time.Now()) {
		t.Fatalf("readable override: current gone=%v, prior gone=%v; want false, true",
			x.Gone(current, time.Now()), x.Gone(prior, time.Now()))
	}
	if err := os.Remove(override); err != nil {
		t.Fatal(err)
	}

	// An unreadable entry mentioning both protects both transcripts.
	unreadable := writeIndexEntryFixture(t, third, "unreadable", other, false, nil, "")
	if err := os.WriteFile(unreadable, []byte(`{"cliSessionId":"`+current+`","priorCliSessionIds":["`+prior+`"],"isArchived":tru`), 0o600); err != nil {
		t.Fatal(err)
	}
	if x := ReadIndexDirs([]string{third}); x.Gone(current, time.Now()) || x.Gone(prior, time.Now()) {
		t.Fatalf("unreadable mention: current gone=%v, prior gone=%v; want false, false",
			x.Gone(current, time.Now()), x.Gone(prior, time.Now()))
	}
	if err := os.Remove(unreadable); err != nil {
		t.Fatal(err)
	}

	// Removing the tombstone retires its retained association.
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if x := ReadIndexDirs([]string{third}); x.Gone(current, time.Now().Add(-time.Hour)) || x.Gone(prior, time.Now().Add(-time.Hour)) {
		t.Fatalf("after marker removal: current gone=%v, prior gone=%v; want false, false",
			x.Gone(current, time.Now().Add(-time.Hour)), x.Gone(prior, time.Now().Add(-time.Hour)))
	}
	if HasRetainedAssociation(marker) {
		t.Fatal("removed marker's retained association was not retired")
	}
}

// TestReadIndexDirsLocalMarkerWithoutObservedEntry verifies that an unseen
// local-only tombstone never widens the age fallback until a readable entry exists.
func TestReadIndexDirsLocalMarkerWithoutObservedEntry(t *testing.T) {
	const (
		neverIndexed = "86730000-0000-4000-8000-000000000211"
		fresh        = "86730000-0000-4000-8000-000000000212"
		readable     = "86730000-0000-4000-8000-000000000213"
		local        = "86730000-0000-4000-8000-000000000311"
	)
	third := t.TempDir()
	indexDir := filepath.Join(third, "claude-code-sessions", "account", "org")
	if err := os.MkdirAll(indexDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(indexDir, "deleted_"+local), []byte("1794736695195"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldAt := time.Now().Add(-time.Hour)
	freshAt := time.Now().Add(-30 * time.Second)
	x := ReadIndexDirs([]string{third})
	if x.Entries != 0 || len(x.Deleted) != 1 || x.Named[neverIndexed] {
		t.Fatalf("invalid control: entries=%d deleted=%d named=%v", x.Entries, len(x.Deleted), x.Named[neverIndexed])
	}
	if x.Gone(neverIndexed, oldAt) || x.Gone(fresh, freshAt) {
		t.Fatalf("zero entries must not trigger age fallback: old=%v fresh=%v", x.Gone(neverIndexed, oldAt), x.Gone(fresh, freshAt))
	}

	writeIndexEntryFixture(t, third, "readable", readable, false, nil, "")
	x = ReadIndexDirs([]string{third})
	if !x.Gone(neverIndexed, oldAt) || x.Gone(fresh, freshAt) || x.Gone(readable, oldAt) {
		t.Fatalf("with readable entry: old=%v fresh=%v readable=%v; want true, false, false",
			x.Gone(neverIndexed, oldAt), x.Gone(fresh, freshAt), x.Gone(readable, oldAt))
	}
}
