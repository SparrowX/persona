package codexhistory

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// Migrated from node/codex_rollout_refresh_test.go (Refs #41307, W13-5D).
// Verifies that list-pass title lookups read only the published snapshot and
// never open session_index.jsonl on cold or mtime-changed reads.
func TestCodexListTitleLookupUsesPublishedSnapshot(t *testing.T) {
	home := t.TempDir()
	const id = "bef00000-0000-4000-8000-000000000010"
	path := filepath.Join(home, "session_index.jsonl")
	if err := os.WriteFile(path, []byte(fmt.Sprintf("{\"id\":%q,\"thread_name\":\"Named thread\"}\n", id)), 0o600); err != nil {
		t.Fatal(err)
	}
	reads := 0
	restore := SwapOpenTitleIndex(func(name string) (*os.File, error) {
		if name == path {
			reads++
		}
		return os.Open(name)
	})
	t.Cleanup(restore)

	var cache TitleCache
	pinned := cache.Published()
	if got := pinned.Title(id); got != "" {
		t.Fatalf("cold list title = %q, want empty", got)
	}
	if reads != 0 {
		t.Fatalf("cold list title lookup opened the index %d times", reads)
	}
	if got := cache.Reload(home).Title(id); got != "Named thread" || reads != 1 {
		t.Fatalf("fresh title = %q after %d opens, want the indexed title after one open", got, reads)
	}
	// A newer mtime must not cause even a new list pass to open the index.
	next := time.Now().Add(time.Minute)
	if err := os.Chtimes(path, next, next); err != nil {
		t.Fatal(err)
	}
	if got := pinned.Title(id); got != "" {
		t.Fatalf("pinned cold pass title = %q, want empty", got)
	}
	if got := cache.Published().Title(id); got != "Named thread" {
		t.Fatalf("new pass published title = %q, want %q", got, "Named thread")
	}
	if reads != 1 {
		t.Fatalf("list title lookup opened the changed index: %d total opens, want 1", reads)
	}
}

func TestTitleSnapshotTracksRenamesAndMatches(t *testing.T) {
	home := t.TempDir()
	const (
		id       = "bef00000-0000-4000-8000-000000000008"
		oldTitle = "Original name"
		newTitle = "Updated name"
	)
	path := filepath.Join(home, "session_index.jsonl")
	content := fmt.Sprintf("{\"id\":%q,\"thread_name\":%q}\n{\"id\":%q,\"thread_name\":%q}\n", id, oldTitle, id, newTitle)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	var cache TitleCache
	snap := cache.Reload(home)
	match := func(want string) func(string) bool {
		return func(title string) bool { return title == want }
	}
	if got := snap.ThreadsNamed(match(newTitle)); !slices.Equal(got, []string{id}) {
		t.Fatalf("threads named %q = %v, want [%s]", newTitle, got, id)
	}
	if !snap.FormerlyNamed(id, match(oldTitle)) || snap.FormerlyNamed(id, match(newTitle)) {
		t.Fatal("former names did not match the previous title only")
	}
}
