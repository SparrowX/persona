package todolist

import (
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"
)

func hotPathFilterSize(tb testing.TB) int {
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
	if raw := os.Getenv("PERSONA_TODO_BENCH_ITEMS"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > 200000 {
			tb.Fatalf("PERSONA_TODO_BENCH_ITEMS = %q, want an integer from 1 to 200000", raw)
		}
		n = v
	}
	return n
}

// hotPathFilterRows mixes active rows, recently closed rows and old closed history. Parent links make the selection
// retain some old ancestors, as the production hot window must.
func hotPathFilterRows(n int, cutoff time.Time) []*row {
	rows := make([]*row, n)
	for i := range rows {
		active := i%3 == 0
		r := &row{id: fmt.Sprintf("todo-%06d", i), active: active}
		if !active {
			at := cutoff.Add(-time.Duration(1+i%1000) * 24 * time.Hour)
			if i%4 == 0 {
				at = cutoff.Add(time.Duration(i%24) * time.Hour)
			}
			r.done = &at
		}
		if i%7 == 0 && i > 0 {
			r.parents = []string{fmt.Sprintf("todo-%06d", i-1)}
		}
		rows[i] = r
	}
	return rows
}

func TestHotPathScaleSmoke(t *testing.T) {
	n := 64
	if testing.Short() {
		n = 16
	}
	cutoff := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	rows := hotPathFilterRows(n, cutoff)
	selected, _, more := Select(rows, cutoff, meta)
	if len(selected) == 0 || len(selected) > n {
		t.Fatalf("selected %d of %d rows (more=%t)", len(selected), n, more)
	}
}

func BenchmarkHotPathScaleSelect(b *testing.B) {
	n := hotPathFilterSize(b)
	cutoff := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	rows := hotPathFilterRows(n, cutoff)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		selected, _, more := Select(rows, cutoff, meta)
		if len(selected) < n/4 {
			b.Fatalf("selected only %d of %d rows (more=%t)", len(selected), n, more)
		}
	}
}
