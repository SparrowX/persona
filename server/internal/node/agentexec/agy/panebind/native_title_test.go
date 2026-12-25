package panebind_test

// Migrated from server/internal/node/agytitle_test.go (#41307, W13-4E).

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/proto"
)

func writeNativeTitleMetadata(t *testing.T, root string, titles map[string]string, at time.Time) string {
	t.Helper()
	conversations := map[string]any{}
	for id, title := range titles {
		conversations[id] = map[string]any{
			"summary":            map[string]any{"ID": id, "Title": title, "Preview": "", "NumSteps": 4, "WorkspaceURIs": []string{}},
			"is_internal":        false,
			"last_modified_time": at.Format(time.RFC3339),
		}
	}
	raw, err := json.Marshal(map[string]any{"conversations": conversations})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, filepath.FromSlash(panebind.MetadataRelPath))
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(file, at, at); err != nil {
		t.Fatal(err)
	}
	return file
}

func sameTitleFile(a, b os.FileInfo) bool {
	return a != nil && b != nil && os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// agy's metadata is parsed again only when its file changes; a file it cannot use gives no title, until it changes.
func TestAgyNativeTitles(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, filepath.FromSlash(panebind.MetadataRelPath))
	cache := map[string]*panebind.AgyTitleBook{}
	resolve := func(id string) string {
		return panebind.AgyResolveNativeTitle(
			path, id, panebind.MetadataMaxBytes, nil,
			func(p string) *panebind.AgyTitleBook { return cache[p] },
			func(p string, book *panebind.AgyTitleBook) { cache[p] = book },
			sameTitleFile,
		)
	}
	if got := resolve(migPbTestID); got != "" {
		t.Fatalf("title without metadata: %q", got)
	}

	at := time.Now().Add(-time.Hour)
	file := writeNativeTitleMetadata(t, root, map[string]string{migPbTestID: "First Title"}, at)
	if got := resolve(migPbTestID); got != "First Title" {
		t.Fatalf("title %q, want First Title", got)
	}
	// The same file, size and time is the file already read (a test of the cache: agy never rewrites it this way).
	writeNativeTitleMetadata(t, root, map[string]string{migPbTestID: "Other Title"}, at)
	if got := resolve(migPbTestID); got != "First Title" {
		t.Fatalf("an unchanged file was parsed again: %q", got)
	}
	at = at.Add(time.Second)
	writeNativeTitleMetadata(t, root, map[string]string{migPbTestID: "Third Title"}, at)
	if got := resolve(migPbTestID); got != "Third Title" {
		t.Fatalf("a changed file was not read again: %q", got)
	}

	for name, contents := range map[string]string{
		"truncated":  `{"conversations":{"` + migPbTestID + `":{"summary":{"Title":"Cut`,
		"no summary": `{"conversations":{"` + migPbTestID + `":{"is_internal":false}}}`,
		"untitled":   `{"conversations":{"` + migPbTestID + `":{"summary":{"Title":"   "}}}}`,
		"other":      `[]`,
	} {
		if err := os.WriteFile(file, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
		at = at.Add(time.Second)
		if err := os.Chtimes(file, at, at); err != nil {
			t.Fatal(err)
		}
		if got := resolve(migPbTestID); got != "" {
			t.Errorf("%s: title %q", name, got)
		}
	}
}

func TestAgyNativeTitleMemoizedPerListPass(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, filepath.FromSlash(panebind.MetadataRelPath))
	now := time.Now()
	writeNativeTitleMetadata(t, root, map[string]string{migPbTestID: "First Pass Title", migPbOtherTestID: "Second Title"}, now)

	cache := map[string]*panebind.AgyTitleBook{}
	resolveIn := func(id string, pass *map[string]*panebind.AgyTitleBook) string {
		return panebind.AgyResolveNativeTitle(
			path, id, panebind.MetadataMaxBytes, pass,
			func(p string) *panebind.AgyTitleBook { return cache[p] },
			func(p string, book *panebind.AgyTitleBook) { cache[p] = book },
			sameTitleFile,
		)
	}
	var pass map[string]*panebind.AgyTitleBook
	if got := resolveIn(migPbTestID, &pass); got != "First Pass Title" {
		t.Fatalf("first lookup = %q", got)
	}
	// Overwriting the recent metadata file mid-pass reuses the pass-pinned book without reparsing per pane.
	writeNativeTitleMetadata(t, root, map[string]string{migPbTestID: "Mutated Title", migPbOtherTestID: "Mutated Second"}, now)
	if got := resolveIn(migPbOtherTestID, &pass); got != "Second Title" {
		t.Fatalf("same-pass lookup = %q, want pinned Second Title", got)
	}
	// A fresh pass observes the updated file.
	var freshPass map[string]*panebind.AgyTitleBook
	if got := resolveIn(migPbOtherTestID, &freshPass); got != "Mutated Second" {
		t.Fatalf("fresh-pass lookup = %q, want Mutated Second", got)
	}
}

func TestIsStandInTitle(t *testing.T) {
	if !panebind.IsStandInTitle(proto.Session{Title: panebind.StandInTitle}, panebind.StandInTitle) {
		t.Fatal("standIn label was not recognized")
	}
	if !panebind.IsStandInTitle(proto.Session{Title: "repo", Cwd: "/work/repo"}, panebind.StandInTitle) {
		t.Fatal("folder basename was not recognized as stand-in")
	}
	if panebind.IsStandInTitle(proto.Session{Title: "Nightly Build", Cwd: "/work/repo"}, panebind.StandInTitle) {
		t.Fatal("real title was treated as stand-in")
	}
}

func TestResolvePaneTitlePrecedence(t *testing.T) {
	isStart := func(title string) bool { return title == ". /tmp/agent-start-1.sh && true" }

	// Clears start-script title and falls back to start prompt when conversation is unknown.
	s := proto.Session{SessionID: "agy-w1-p1", Cwd: "/work/repo", Title: ". /tmp/agent-start-1.sh && true"}
	if !panebind.ResolvePaneTitle(&s, "", "agy", panebind.StandInTitle, isStart, nil, nil, nil, func() string { return "Start prompt" }) {
		t.Fatal("expected start prompt fallback")
	}
	if s.Title != "Start prompt" || s.TitleManual || s.TitleSource != proto.TitleSourcePrompt {
		t.Fatalf("got %+v", s)
	}

	// Companion stand-in title is skipped in favor of native metadata title, while manual stand-in wins.
	s = proto.Session{SessionID: "agy-w1-p1", Cwd: "/work/repo", Title: "agy"}
	panebind.ResolvePaneTitle(&s, migPbTestID, "agy", panebind.StandInTitle, isStart,
		func(string) (proto.Session, bool) { return proto.Session{Title: "repo", Cwd: "/work/repo"}, true },
		func() string { return "Native Title" },
		func() string { return "First Prompt" },
		func() string { return "Start Prompt" },
	)
	if s.Title != "Native Title" || s.TitleSource != proto.TitleSourceUnknown {
		t.Fatalf("native title did not beat stand-in companion title: %+v", s)
	}

	s = proto.Session{SessionID: "agy-w1-p1", Cwd: "/work/repo", Title: "agy"}
	panebind.ResolvePaneTitle(&s, migPbTestID, "agy", panebind.StandInTitle, isStart,
		func(string) (proto.Session, bool) {
			return proto.Session{Title: "repo", Cwd: "/work/repo", TitleManual: true, TitleSource: proto.TitleSourceManual}, true
		},
		func() string { return "Native Title" },
		func() string { return "First Prompt" },
		func() string { return "Start Prompt" },
	)
	if s.Title != "repo" || !s.TitleManual || s.TitleSource != proto.TitleSourceManual {
		t.Fatalf("manual companion title did not win: %+v", s)
	}
}

func TestAgyResolveNativeTitleMultiRootNoThrash(t *testing.T) {
	root1 := t.TempDir()
	root2 := t.TempDir()
	at := time.Now().Add(-time.Hour)
	writeNativeTitleMetadata(t, root1, map[string]string{migPbTestID: "Account One Title"}, at)
	writeNativeTitleMetadata(t, root2, map[string]string{migPbOtherTestID: "Account Two Title"}, at)

	cache := map[string]*panebind.AgyTitleBook{}
	resolve := func(root, id string) string {
		path := filepath.Join(root, filepath.FromSlash(panebind.MetadataRelPath))
		return panebind.AgyResolveNativeTitle(
			path, id, panebind.MetadataMaxBytes, nil,
			func(p string) *panebind.AgyTitleBook { return cache[p] },
			func(p string, book *panebind.AgyTitleBook) { cache[p] = book },
			sameTitleFile,
		)
	}
	if got := resolve(root1, migPbTestID); got != "Account One Title" {
		t.Fatalf("root1 = %q", got)
	}
	if got := resolve(root2, migPbOtherTestID); got != "Account Two Title" {
		t.Fatalf("root2 = %q", got)
	}
	// Same-size, same-mtime rewrites confirm per-path cache entries do not evict each other.
	writeNativeTitleMetadata(t, root1, map[string]string{migPbTestID: "Rewritten One YYY"}, at)
	writeNativeTitleMetadata(t, root2, map[string]string{migPbOtherTestID: "Rewritten Two ZZZ"}, at)
	if got := resolve(root1, migPbTestID); got != "Account One Title" {
		t.Fatalf("root1 cache thrashed: %q", got)
	}
	if got := resolve(root2, migPbOtherTestID); got != "Account Two Title" {
		t.Fatalf("root2 cache thrashed: %q", got)
	}
}
