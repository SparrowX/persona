package codexmodel_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexmodel"
)

type testEffort struct{ Level string }

func TestHomeFileCacheReusesAndReloadsOnChange(t *testing.T) {
	home := t.TempDir()
	file := filepath.Join(home, "models_cache.json")
	if err := os.WriteFile(file, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	cache := codexmodel.NewHomeFileCache[testEffort]()
	loads := 0
	load := func(string) map[string]testEffort {
		loads++
		return map[string]testEffort{"gpt-a": {Level: "low"}}
	}

	e, ok := cache.Lookup(file, home, "gpt-a", load)
	if !ok || e.Level != "low" {
		t.Fatalf("lookup = %+v %v", e, ok)
	}
	if _, ok := cache.Lookup(file, home, "gpt-a", load); !ok || loads != 1 {
		t.Fatalf("unchanged file reloaded %d times", loads)
	}

	future := time.Now().Add(time.Hour)
	if err := os.Chtimes(file, future, future); err != nil {
		t.Fatal(err)
	}
	if _, ok := cache.Lookup(file, home, "gpt-a", load); !ok || loads != 2 {
		t.Fatalf("changed file not reloaded: loads=%d ok=%v", loads, ok)
	}

	if _, ok := cache.Lookup(file, home, "missing", load); ok {
		t.Fatal("missing model must report listed=false")
	}
	if _, ok := cache.Lookup(file, "", "gpt-a", load); ok {
		t.Fatal("empty home must report listed=false")
	}
	if _, ok := cache.Lookup(file, home, "", load); ok {
		t.Fatal("empty model must report listed=false")
	}
}

func TestHomeFileCacheMissingFile(t *testing.T) {
	cache := codexmodel.NewHomeFileCache[testEffort]()
	loads := 0
	_, ok := cache.Lookup(filepath.Join(t.TempDir(), "absent.json"), t.TempDir(), "gpt-a",
		func(string) map[string]testEffort { loads++; return nil })
	if ok || loads != 0 {
		t.Fatalf("missing file: ok=%v loads=%d", ok, loads)
	}
}
