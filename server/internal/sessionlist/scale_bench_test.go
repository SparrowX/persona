package sessionlist

import (
	"fmt"
	"os"
	"strconv"
	"testing"
)

func hotPathIndexSize(tb testing.TB) int {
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
		n = 256
	}
	if raw := os.Getenv("PERSONA_CATALOG_BENCH_SESSIONS"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > 200000 {
			tb.Fatalf("PERSONA_CATALOG_BENCH_SESSIONS = %q, want an integer from 1 to 200000", raw)
		}
		n = v
	}
	return n
}

func hotPathIndexItems(n int) []Item {
	items := make([]Item, n)
	states := [...]string{"working", "needs_you", "idle"}
	projects := max(1, n/4)
	groups := max(1, n/16)
	for i := range items {
		id := fmt.Sprintf("session-%06d", i)
		item := testItem(id, i)
		item.Machine = fmt.Sprintf("machine-%02d", i%8)
		item.Project = fmt.Sprintf("workspace/repo-%04d", i%projects)
		item.Group = fmt.Sprintf("space-%03d", i%groups)
		item.State = states[i%len(states)]
		item.SearchText = "Synthetic session " + id
		items[i] = item
	}
	return items
}

func TestHotPathScaleSmoke(t *testing.T) {
	n := 64
	if testing.Short() {
		n = 16
	}
	var index Index
	index.Replace("synthetic", hotPathIndexItems(n))
	counts, err := index.PlaceCounts(Options{})
	if err != nil {
		t.Fatal(err)
	}
	if counts.Total != n || len(counts.Project) == 0 || len(counts.Group) == 0 {
		t.Fatalf("place counts total=%d projects=%d groups=%d, want %d sessions", counts.Total, len(counts.Project), len(counts.Group), n)
	}
}

func BenchmarkHotPathScalePlaceCounts(b *testing.B) {
	n := hotPathIndexSize(b)
	var index Index
	index.Replace("synthetic", hotPathIndexItems(n))
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		counts, err := index.PlaceCounts(Options{})
		if err != nil || counts.Total != n {
			b.Fatalf("place counts total=%d, want %d: %v", counts.Total, n, err)
		}
	}
}
