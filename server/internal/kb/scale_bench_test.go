package kb

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func hotPathKBSize(tb testing.TB) int {
	tb.Helper()
	scale := os.Getenv("PERSONA_HOT_PATH_SCALE")
	if scale == "" {
		scale = "large"
	}
	if scale != "large" && scale != "small" {
		tb.Fatalf("PERSONA_HOT_PATH_SCALE = %q, want large or small", scale)
	}
	n := 10000
	if scale == "small" {
		n = 1000
	}
	if raw := os.Getenv("PERSONA_KB_BENCH_ENTRIES"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > 200000 {
			tb.Fatalf("PERSONA_KB_BENCH_ENTRIES = %q, want an integer from 1 to 200000", raw)
		}
		n = v
	}
	return n
}

// newHotPathKBStore writes metadata-only English documents through the same Store API the manager uses. The cache is
// allowed to hold the whole fixture for the warm-cache benchmark; the cold benchmark uses a fresh Store with an empty
// cache, and DiskUse walks the files independently of that cache.
func newHotPathKBStore(tb testing.TB, n int) (*Store, string) {
	tb.Helper()
	dir := tb.TempDir()
	st, err := NewStore(dir)
	if err != nil {
		tb.Fatal(err)
	}
	// FNV shards do not receive exactly equal shares. Keep several times the nominal entry and byte capacity so a
	// full warm scan cannot turn into a disk reread because one shard's FIFO overflowed.
	st.SetItemMetaCacheLimits(4*n+1024, int64(n)*16384+64<<20)
	// NewStore writes a root README. This fixture counts only its synthetic documents, so remove that extra indexable
	// file before writing them.
	if err := os.Remove(filepath.Join(dir, "README.md")); err != nil && !os.IsNotExist(err) {
		tb.Fatalf("remove generated README: %v", err)
	}
	base := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	for i := range n {
		at := base.Add(time.Duration(i) * time.Minute)
		item := &Item{
			Kind:       KindDoc,
			ID:         fmt.Sprintf("scale-doc-%06d", i),
			Title:      fmt.Sprintf("Synthetic English design note %06d", i),
			Summary:    "Synthetic metadata-only document for a scale benchmark",
			At:         at,
			ModifiedAt: at,
		}
		if err := st.PutItem(item); err != nil {
			tb.Fatalf("write synthetic document %d: %v", i, err)
		}
	}
	// Search-index updates deliberately skip files written in the last few seconds. Age every data file so the first
	// benchmark update really indexes the fixture instead of leaving it all in Waiting.
	if err := ageFiles(dir, time.Hour); err != nil {
		tb.Fatalf("age synthetic documents: %v", err)
	}
	return st, dir
}

// touchHotPathDocs changes only mtimes, keeping bytes identical. Two successive rewrites exercise the index's
// content-digest path: the first reread remembers the digest, and the second reports every file as Unchanged.
func touchHotPathDocs(tb testing.TB, dir string, at time.Time) {
	tb.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, KindDoc, "*.json"))
	if err != nil {
		tb.Fatal(err)
	}
	if len(paths) == 0 {
		tb.Fatal("no synthetic document files to touch")
	}
	for _, path := range paths {
		if err := os.Chtimes(path, at, at); err != nil {
			tb.Fatalf("touch %s: %v", path, err)
		}
	}
}

func TestHotPathScaleSmoke(t *testing.T) {
	n := 32
	if testing.Short() {
		n = 8
	}
	st, dir := newHotPathKBStore(t, n)
	ctx := context.Background()
	cold := &Store{Dir: dir}
	items, err := cold.ItemsContext(ctx, KindDoc)
	if err != nil || len(items) != n {
		t.Fatalf("cold metadata scan returned %d documents, want %d: %v", len(items), n, err)
	}
	if _, err := st.ItemsContext(ctx, KindDoc); err != nil {
		t.Fatalf("prime warm metadata cache: %v", err)
	}
	readsBefore := st.itemMeta.reads.Load()
	items, err = st.ItemsContext(ctx, KindDoc)
	if err != nil || len(items) != n {
		t.Fatalf("warm metadata scan returned %d documents, want %d: %v", len(items), n, err)
	}
	if reads := st.itemMeta.reads.Load() - readsBefore; reads != 0 {
		t.Fatalf("warm metadata scan reread %d files; the FIFO cache did not hold the fixture", reads)
	}
	files, _, err := st.DiskUse(ctx)
	if err != nil || files == 0 {
		t.Fatalf("disk use files=%d: %v", files, err)
	}
	engine := &Engine{Store: st}
	counts, err := engine.EntryCounts(ctx)
	if err != nil || counts[KindDoc] != n {
		t.Fatalf("entry counts=%v, want %d documents: %v", counts, n, err)
	}
	first, err := engine.UpdateSearchIndex(ctx)
	if err != nil {
		t.Fatalf("build search index: %v", err)
	}
	if first.Files != n || first.Read != n || first.Waiting != 0 {
		t.Fatalf("first search-index update = %+v, want %d files read and none waiting", first, n)
	}
	second, err := engine.UpdateSearchIndex(ctx)
	if err != nil {
		t.Fatalf("unchanged search-index update: %v", err)
	}
	if second.Files != n || second.Read != 0 || second.Waiting != 0 {
		t.Fatalf("immediate unchanged search-index update = %+v, want %d files alive and none reread", second, n)
	}

	// Unchanged counts a reread whose bytes match the remembered digest, not a stat-unchanged file (which is not
	// reread at all). Two mtime-only rewrites reach that path: the first primes the digest, the second must report
	// every document Unchanged.
	touchHotPathDocs(t, dir, time.Now().Add(-2*time.Hour))
	if _, err := engine.UpdateSearchIndex(ctx); err != nil {
		t.Fatalf("prime search-index content digests: %v", err)
	}
	touchHotPathDocs(t, dir, time.Now().Add(-90*time.Minute))
	rewritten, err := engine.UpdateSearchIndex(ctx)
	if err != nil {
		t.Fatalf("identical-content search-index update: %v", err)
	}
	if rewritten.Unchanged != n || rewritten.Read != 0 || rewritten.Waiting != 0 {
		t.Fatalf("identical-content rewrite = %+v, want %d unchanged and none newly read", rewritten, n)
	}
}

func BenchmarkHotPathScaleKB(b *testing.B) {
	n := hotPathKBSize(b)
	st, dir := newHotPathKBStore(b, n)
	ctx := context.Background()

	b.Run("cold_metadata_scan", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			cold := &Store{Dir: dir}
			items, err := cold.ItemsContext(ctx, KindDoc)
			if err != nil || len(items) != n {
				b.Fatalf("cold scan returned %d documents, want %d: %v", len(items), n, err)
			}
		}
	})

	b.Run("warm_metadata_cache", func(b *testing.B) {
		if _, err := st.ItemsContext(ctx, KindDoc); err != nil {
			b.Fatal(err)
		}
		readsBefore := st.itemMeta.reads.Load()
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			items, err := st.ItemsContext(ctx, KindDoc)
			if err != nil || len(items) != n {
				b.Fatalf("warm scan returned %d documents, want %d: %v", len(items), n, err)
			}
		}
		if reads := st.itemMeta.reads.Load() - readsBefore; reads != 0 {
			b.Fatalf("warm scan reread %d files; enlarge the shard cache", reads)
		}
	})

	b.Run("disk_scan", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			files, _, err := st.DiskUse(ctx)
			if err != nil || files == 0 {
				b.Fatalf("disk use files=%d: %v", files, err)
			}
		}
	})

	b.Run("entry_counts", func(b *testing.B) {
		engine := &Engine{Store: st}
		if _, err := engine.EntryCounts(ctx); err != nil {
			b.Fatal(err)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			counts, err := engine.EntryCounts(ctx)
			if err != nil || counts[KindDoc] != n {
				b.Fatalf("entry counts=%v, want %d documents: %v", counts, n, err)
			}
		}
	})

	b.Run("search_index_unchanged", func(b *testing.B) {
		engine := &Engine{Store: st}
		first, err := engine.UpdateSearchIndex(ctx)
		if err != nil {
			b.Fatal(err)
		}
		if first.Files != n || first.Read != n || first.Waiting != 0 {
			b.Fatalf("first index update = %+v, want %d files read and none waiting", first, n)
		}
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			stats, err := engine.UpdateSearchIndex(ctx)
			if err != nil || stats.Read != 0 || stats.Waiting != 0 {
				b.Fatalf("unchanged index update = %+v, want no rereads: %v", stats, err)
			}
		}
	})
}
