package codexhistory

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeBenchRollout(b *testing.B, home, id, cwd string, day, written time.Time) {
	b.Helper()
	codex := filepath.Join(home, ".codex")
	dir := filepath.Join(codex, "sessions", day.Format("2006"), day.Format("01"), day.Format("02"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		b.Fatal(err)
	}
	line := `{"timestamp":"2026-01-01T00:00:00Z","type":"session_meta","payload":{"id":"` + id + `","cwd":"` + cwd + `"}}`
	p := filepath.Join(dir, "rollout-"+day.Format("2006-01-02T15-04-05")+"-"+id+".jsonl")
	if err := os.WriteFile(p, []byte(line+"\n"), 0o644); err != nil {
		b.Fatal(err)
	}
	if err := os.Chtimes(p, written, written); err != nil {
		b.Fatal(err)
	}
}

// Migrated from node/codex_rollouts_bench_test.go (Refs #41307, W13-5D).
// BenchmarkRolloutsOlder: one 5 s refresh of a home with 5,000 rollouts in day
// directories before the window (listed once a minute, each still checked on
// every refresh) and a few recent ones.
func BenchmarkRolloutsOlder(b *testing.B) {
	home := b.TempDir()
	codex := filepath.Join(home, ".codex")
	now := time.Now()
	for i := range 5000 {
		day := now.AddDate(0, 0, -(20 + i%300))
		writeBenchRollout(b, home, fmt.Sprintf("%08x-0000-4000-8000-%012x", i, i), "/w", day, day)
	}
	for i := range 5 {
		writeBenchRollout(b, home, fmt.Sprintf("%08x-1111-4000-8000-%012x", i, i), "/w", now, now)
	}
	scanner := NewRolloutScanner(nil)
	scan := func() []ScannedRollout {
		cur := time.Now()
		return scanner.Scan(
			codex, cur, testScanWindow, time.Minute, metaTestSettle,
			RecentRolloutDirs(codex, cur, testScanWindow),
			filepath.Glob, filepath.Glob, rolloutID, nil, nil, nil,
		).Rollouts
	}
	scanner.ExpireOlder()
	if got := len(scan()); got != 5 {
		b.Fatalf("rollouts in the window: %d, want 5", got)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		scan()
	}
}
