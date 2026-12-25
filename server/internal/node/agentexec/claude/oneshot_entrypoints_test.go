package claude

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReadEntrypointsAcrossChunks(t *testing.T) {
	dir := t.TempDir()
	for pad := oneShotTail - 64; pad <= oneShotTail+64; pad++ {
		p := filepath.Join(dir, fmt.Sprint(pad)+".jsonl")
		line := `{"type":"assistant","entrypoint":"sdk-cli"}` + "\n" + `{"type":"api-request-blob","blob":"` + strings.Repeat("b", pad) + `"}` + "\n"
		if err := os.WriteFile(p, []byte(`{"type":"user","entrypoint":"sdk-cli"}`+"\n"+line), 0o600); err != nil {
			t.Fatal(err)
		}
		st, _ := os.Stat(p)
		if first, last := readEntrypoints(p, st.Size()); first != "sdk-cli" || last != "sdk-cli" {
			t.Fatalf("pad %d: first %q last %q", pad, first, last)
		}
	}
}

func TestReadFirstEntrypointReach(t *testing.T) {
	text := strings.Repeat("x", 120<<10) + `"entrypoint":"sdk-cli"` + "\n"
	if got := ReadFirstEntrypoint(strings.NewReader(text), 64<<10); got != "" {
		t.Fatalf("within 64 KiB: got %q, want none", got)
	}
	if got := ReadFirstEntrypoint(strings.NewReader(text), 128<<10); got != "sdk-cli" {
		t.Fatalf("within 128 KiB: got %q, want sdk-cli", got)
	}
	if got := ReadFirstEntrypoint(strings.NewReader(text), 96<<10); got != "" {
		t.Fatalf("past a bounded reach: got %q, want none", got)
	}
}

func TestReadFirstEntrypointAcrossChunks(t *testing.T) {
	for at := oneShotTail - len(`"entrypoint":"`) - 2; at <= oneShotTail+len(`"entrypoint":"`)+2; at++ {
		text := strings.Repeat("x", at) + `"entrypoint":"sdk-cli"` + "\n"
		if got := ReadFirstEntrypoint(strings.NewReader(text), FirstEntrypointReach); got != "sdk-cli" {
			t.Fatalf("key at %d: got %q, want sdk-cli", at, got)
		}
	}
}

func TestEntrypointCacheLookupAndInvalidation(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "s.jsonl")
	old := time.Now().Add(-time.Hour).Truncate(time.Second)

	write := func(body string, mod time.Time) os.FileInfo {
		t.Helper()
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mod, mod); err != nil {
			t.Fatal(err)
		}
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}

	var cache entrypointCache
	st1 := write(`{"type":"user","entrypoint":"sdk-cli"}`+"\n", old)
	if first, last := cache.lookup(p, st1); first != "sdk-cli" || last != "sdk-cli" {
		t.Fatalf("first lookup = %q, %q", first, last)
	}

	// Same size and mtime: cached mark is returned without re-reading.
	stSame := write(`{"type":"user","entrypoint":"cli-xyz"}`+"\n", old)
	if stSame.Size() != st1.Size() || !stSame.ModTime().Equal(st1.ModTime()) {
		t.Fatalf("test setup requires matching size and mtime")
	}
	if first, last := cache.lookup(p, stSame); first != "sdk-cli" || last != "sdk-cli" {
		t.Fatalf("unchanged file re-read: %q, %q", first, last)
	}

	// Mtime changes: cache invalidates and reads the new entrypoint.
	stMoved := write(`{"type":"user","entrypoint":"cli-xyz"}`+"\n", old.Add(time.Second))
	if first, last := cache.lookup(p, stMoved); first != "" || last != "cli-xyz" {
		t.Fatalf("mtime-changed lookup = %q, %q, want \"\", \"cli-xyz\"", first, last)
	}

	// Size changes with same mtime: cache invalidates.
	stGrown := write(`{"type":"user","entrypoint":"sdk-cli","extra":1}`+"\n", old.Add(time.Second))
	if first, last := cache.lookup(p, stGrown); first != "sdk-cli" || last != "sdk-cli" {
		t.Fatalf("size-changed lookup = %q, %q, want sdk-cli", first, last)
	}
}

func TestEntrypointCacheClearsOverLimit(t *testing.T) {
	dir := t.TempDir()
	cache := entrypointCache{limit: 2}
	for i := range 4 {
		p := filepath.Join(dir, fmt.Sprintf("%d.jsonl", i))
		if err := os.WriteFile(p, []byte(`{"entrypoint":"cli"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		cache.lookup(p, st)
	}
	if got := len(cache.byPath); got > 2 {
		t.Fatalf("cache size %d exceeded limit 2 after reset", got)
	}
}
