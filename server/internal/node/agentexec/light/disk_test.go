package light

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func writeDiskSession(t *testing.T, sessions, dir, id, title, cwd string, modified time.Time) string {
	t.Helper()
	d := filepath.Join(sessions, dir)
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	q := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	body := ""
	if title != "" {
		body += `{"type":"title","v":1,"title":` + q(title) + "}\n"
	}
	body += `{"type":"session","version":3,"id":"` + id + `","cwd":` + q(cwd) + `,"title":` + q(title) + "}\n"
	p := filepath.Join(d, "2026-11-09T00-00-00-000Z_"+id+".jsonl")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, modified, modified); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDiskScanOrderCacheAndBadLines(t *testing.T) {
	home := t.TempDir()
	sessions := filepath.Join(home, ".omp", "agent", "sessions")
	now := time.Now()
	writeDiskSession(t, sessions, "-w-app", "id-1", "fix the parser", "/w/app", now.Add(-time.Minute))
	writeDiskSession(t, sessions, "-w-lib", "id-2", "", "/w/lib", now.Add(-2*time.Minute))
	writeDiskSession(t, sessions, "-w-old", "id-3", "old", "/w/old", now.Add(-8*24*time.Hour))

	d := NewDiskStore()
	rows := d.Sessions(sessions)
	if len(rows) != 2 {
		t.Fatalf("rows %+v", rows)
	}
	if rows[0].ID != "id-1" || rows[0].Title != "fix the parser" || rows[1].ID != "id-2" {
		t.Fatalf("order/fields wrong: %+v", rows)
	}
	reads := d.Reads
	if got := d.Sessions(sessions); len(got) != 2 || d.Reads != reads {
		t.Fatalf("cache window rescanned: reads %d -> %d", reads, d.Reads)
	}

	// A changed file is read again.
	writeDiskSession(t, sessions, "-w-app", "id-1", "fix the parser", "/w/app", now)
	d.At = time.Time{}
	_ = d.Sessions(sessions)
	if d.Reads != reads+1 {
		t.Fatalf("one changed file should be read once more: %d -> %d", reads, d.Reads)
	}
}

func TestDiskScanCap(t *testing.T) {
	sessions := filepath.Join(t.TempDir(), "sessions")
	now := time.Now()
	for i := range diskMax + 5 {
		id := fmt.Sprintf("id-%012d", i)
		writeDiskSession(t, sessions, "-w-many", id, "", "/w/many", now.Add(-time.Duration(i)*time.Second))
	}
	d := NewDiskStore()
	rows := d.Sessions(sessions)
	if len(rows) != diskMax {
		t.Fatalf("%d rows", len(rows))
	}
	if rows[0].ID != "id-000000000000" || !rows[0].Modified.After(rows[1].Modified) {
		t.Fatalf("not newest first: %+v", rows[:2])
	}
}

func TestDiskScanSlowGoesOn(t *testing.T) {
	sessions := filepath.Join(t.TempDir(), "sessions")
	now := time.Now()
	for i := 1; i <= 3; i++ {
		writeDiskSession(t, sessions, fmt.Sprintf("-w-slow%d", i), fmt.Sprintf("id-%d", i), "slow", "/w/slow",
			now.Add(-time.Duration(i)*time.Minute))
	}
	d := NewDiskStore()
	d.Timeout = time.Nanosecond
	var rows []DiskSession
	for scan := 0; scan < 3 && len(rows) == 0; scan++ {
		d.At = time.Time{}
		rows = d.Sessions(sessions)
	}
	if len(rows) != 3 {
		t.Fatalf("slow disk listed %d, want 3", len(rows))
	}
	if d.Reads != 3 {
		t.Fatalf("read %d heads for 3 files", d.Reads)
	}
}

func TestDiskStoreTimeoutWriteIsSynchronized(t *testing.T) {
	sessions := filepath.Join(t.TempDir(), "sessions")
	if err := os.MkdirAll(sessions, 0o700); err != nil {
		t.Fatal(err)
	}
	d := NewDiskStore()
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(2)
		go func() { defer wg.Done(); d.setTimeout(time.Millisecond) }()
		go func() { defer wg.Done(); _ = d.Sessions(sessions) }()
	}
	wg.Wait()
}

func TestFullIndexDedupsNewestFirst(t *testing.T) {
	sessions := filepath.Join(t.TempDir(), "sessions")
	now := time.Now()
	// Same id in two encoded cwd dirs; the newest file wins.
	writeDiskSession(t, sessions, "-w-a", "dup", "older", "/w/a", now.Add(-2*time.Hour))
	writeDiskSession(t, sessions, "-w-b", "dup", "newer", "/w/b", now.Add(-time.Minute))
	writeDiskSession(t, sessions, "-w-c", "other", "other", "/w/c", now.Add(-30*24*time.Hour))

	idx := NewFullIndex()
	rows := idx.Sessions(sessions)
	if len(rows) != 2 {
		t.Fatalf("want deduped 2 rows, got %+v", rows)
	}
	if rows[0].ID != "dup" || rows[0].Title != "newer" || rows[0].Cwd != "/w/b" {
		t.Fatalf("newest duplicate should win: %+v", rows[0])
	}
	if s, ok := idx.Find(sessions, "other"); !ok || s.ID != "other" {
		t.Fatalf("Find other failed: %+v %v", s, ok)
	}
}

// Migrated from server/internal/node/ompdisk_test.go: pure DiskStore scan, bad-line tolerance, missing-dir/cap, and
// slow-scan continuation checks.

func TestOmpDiskScan(t *testing.T) {
	t.Setenv("PI_CODING_AGENT_DIR", "")
	home := t.TempDir()
	sessions := filepath.Join(AgentDir(home), "sessions")
	now := time.Now()
	writeDiskSession(t, sessions, "-w-app", "01a10000-0000-7000-8000-000000000001", "fix the parser", "/w/app", now.Add(-time.Minute))
	writeDiskSession(t, sessions, "-w-lib", "01a10000-0000-7000-8000-000000000002", "", "/w/lib", now.Add(-2*time.Minute))
	writeDiskSession(t, sessions, "-w-old", "01a10000-0000-7000-8000-000000000003", "old", "/w/old", now.Add(-8*24*time.Hour))

	d := NewDiskStore()
	rows := d.Sessions(sessions)
	if len(rows) != 2 {
		t.Fatalf("rows %+v", rows)
	}
	if rows[0].ID != "01a10000-0000-7000-8000-000000000001" || rows[0].Title != "fix the parser" ||
		rows[0].Cwd != "/w/app" || rows[1].ID != "01a10000-0000-7000-8000-000000000002" {
		t.Fatalf("rows %+v", rows)
	}
	reads := d.Reads
	_ = d.Sessions(sessions)
	if d.Reads != reads {
		t.Fatalf("the files were read again within the cache window")
	}

	// A changed file is read again; an unchanged one is not.
	p := writeDiskSession(t, sessions, "-w-app", "01a10000-0000-7000-8000-000000000001", "fix the parser", "/w/app", now)
	d.At = time.Time{}
	_ = d.Sessions(sessions)
	if d.Reads != reads+1 {
		t.Fatalf("one changed file read %d times", d.Reads-reads)
	}
	_ = p
}

// A file with a cut last line or a corrupt line does not lose the session: what parses is used.
func TestOmpDiskToleratesBadLines(t *testing.T) {
	t.Setenv("PI_CODING_AGENT_DIR", "")
	home := t.TempDir()
	sessions := filepath.Join(AgentDir(home), "sessions")
	dPath := filepath.Join(sessions, "-w-x")
	if err := os.MkdirAll(dPath, 0o700); err != nil {
		t.Fatal(err)
	}
	id := "01a10000-0000-7000-8000-000000000004"
	body := "not json\n" +
		`{"type":"session","version":3,"id":"` + id + `","cwd":"/w/x"}` + "\n" +
		`{"type":"custom","customType":"persona-host","data":{"host":"herdr"` + "\n" // cut by the writer
	if err := os.WriteFile(filepath.Join(dPath, "t_"+id+".jsonl"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	store := NewDiskStore()
	rows := store.Sessions(sessions)
	if len(rows) != 1 || rows[0].ID != id || rows[0].Cwd != "/w/x" {
		t.Fatalf("rows %+v", rows)
	}
}

// At most diskMax rows, newest first; no directory at all is an empty list, no error.
func TestOmpDiskCapAndMissingDir(t *testing.T) {
	t.Setenv("PI_CODING_AGENT_DIR", "")
	home := t.TempDir()
	sessions := filepath.Join(AgentDir(home), "sessions")
	store := NewDiskStore()
	if rows := store.Sessions(sessions); len(rows) != 0 {
		t.Fatalf("no directory: %+v", rows)
	}
	store.At = time.Time{} // the directory appears: the next list scans it
	now := time.Now()
	for i := range diskMax + 5 {
		id := fmt.Sprintf("01a10000-0000-7000-8000-%012d", i)
		writeDiskSession(t, sessions, "-w-many", id, "", "/w/many", now.Add(-time.Duration(i)*time.Second))
	}
	rows := store.Sessions(sessions)
	if len(rows) != diskMax {
		t.Fatalf("%d rows", len(rows))
	}
	if rows[0].ID != "01a10000-0000-7000-8000-000000000000" || !rows[0].Modified.After(rows[1].Modified) {
		t.Fatalf("not newest first: %+v", rows[:2])
	}
}

// A scan that runs out of time keeps the heads it read, so the next scan reads only the files it has not seen: a slow
// disk gets through them in a few scans instead of stopping at the same file every time.
func TestOmpDiskSlowScanGoesOn(t *testing.T) {
	t.Setenv("PI_CODING_AGENT_DIR", "")
	home := t.TempDir()
	sessions := filepath.Join(AgentDir(home), "sessions")
	now := time.Now()
	for i := 1; i <= 3; i++ {
		id := fmt.Sprintf("01a10000-0000-7000-8000-00000000002%d", i)
		writeDiskSession(t, sessions, fmt.Sprintf("-w-slow%d", i), id, "slow", "/w/slow", now.Add(-time.Duration(i)*time.Minute))
	}
	store := NewDiskStore()
	store.setTimeout(time.Nanosecond) // every scan runs out of time after its first read
	var rows []DiskSession
	for scan := 0; scan < 3 && len(rows) == 0; scan++ {
		store.At = time.Time{}
		rows = store.Sessions(sessions)
	}
	if len(rows) != 3 {
		t.Fatalf("three scans of a slow disk listed %d sessions, want 3", len(rows))
	}
	if r := store.Reads; r != 3 {
		t.Fatalf("read %d heads for 3 files", r)
	}
}
