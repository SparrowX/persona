package sessioncache

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/sessionlist"
)

func hotPathCatalogSize(tb testing.TB) int {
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

type hotPathCatalogFixture struct {
	index   *sessionlist.Index
	counts  sessionlist.PlaceCounts
	rows    []spaceRow
	origins map[sessionlist.Place]string
}

func newHotPathCatalogFixture(tb testing.TB, n int) *hotPathCatalogFixture {
	tb.Helper()
	items := make([]sessionlist.Item, n)
	rows := make([]spaceRow, n)
	states := [...]string{"working", "needs_you", "idle"}
	projects := max(1, n/4)
	groups := max(1, n/16)
	for i := range items {
		machine := fmt.Sprintf("machine-%02d", i%8)
		project := fmt.Sprintf("workspace/repo-%04d", i%projects)
		group := fmt.Sprintf("space-%03d", i%groups)
		items[i] = sessionlist.Item{
			ID:      fmt.Sprintf("session-%06d", i),
			Machine: machine,
			Project: project,
			Group:   group,
			State:   states[i%len(states)],
		}
		rows[i] = spaceRow{
			MachineID:    machine,
			SpaceID:      group,
			SpaceName:    fmt.Sprintf("Synthetic space %02d", i%16),
			WorkspaceCwd: project,
		}
	}
	var index sessionlist.Index
	index.Replace("synthetic", items)
	counts, err := index.PlaceCounts(sessionlist.Options{})
	if err != nil {
		tb.Fatal(err)
	}
	origins := make(map[sessionlist.Place]string, len(counts.Project))
	for place := range counts.Project {
		origins[place] = "https://example.invalid/org/" + strings.ReplaceAll(place.Key, "/", "-")
	}
	return &hotPathCatalogFixture{index: &index, counts: counts, rows: rows, origins: origins}
}

func (f *hotPathCatalogFixture) attrs() map[sessionlist.Place]SpaceAttr {
	return CollectSpaceAttrs(f.rows, f.counts.Group)
}

func (f *hotPathCatalogFixture) build(attrs map[sessionlist.Place]SpaceAttr) Catalog {
	return BuildCatalog(f.counts, func(string) bool { return true }, f.origins, attrs)
}

func TestHotPathScaleSmoke(t *testing.T) {
	n := 64
	if testing.Short() {
		n = 16
	}
	f := newHotPathCatalogFixture(t, n)
	attrs := f.attrs()
	catalog := f.build(attrs)
	if catalog.Total != n || len(catalog.Projects) == 0 || len(catalog.Spaces) == 0 {
		t.Fatalf("catalog total=%d projects=%d spaces=%d, want %d sessions", catalog.Total, len(catalog.Projects), len(catalog.Spaces), n)
	}
}

func BenchmarkHotPathScaleCatalog(b *testing.B) {
	n := hotPathCatalogSize(b)
	f := newHotPathCatalogFixture(b, n)
	b.Run("collect_space_attrs", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			attrs := f.attrs()
			if len(attrs) == 0 {
				b.Fatal("no space attributes collected")
			}
		}
	})
	attrs := f.attrs()
	b.Run("build_catalog", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			catalog := f.build(attrs)
			if catalog.Total != n {
				b.Fatalf("catalog total=%d, want %d", catalog.Total, n)
			}
		}
	})
	b.Run("index_to_catalog", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			counts, err := f.index.PlaceCounts(sessionlist.Options{})
			if err != nil {
				b.Fatal(err)
			}
			attrs := CollectSpaceAttrs(f.rows, counts.Group)
			catalog := BuildCatalog(counts, func(string) bool { return true }, f.origins, attrs)
			if catalog.Total != n {
				b.Fatalf("catalog total=%d, want %d", catalog.Total, n)
			}
		}
	})
}
