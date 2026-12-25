package codexdiscovery_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
)

func TestSessionVersionCache(t *testing.T) {
	cache := codexdiscovery.NewSessionVersionCache()
	reads := 0
	read := func(path string) string {
		reads++
		return "0.172.0"
	}

	if v := cache.Version("rollout-a", read); v != "0.172.0" {
		t.Fatalf("version = %q", v)
	}
	if v := cache.Version("rollout-a", read); v != "0.172.0" {
		t.Fatalf("cached version = %q", v)
	}
	if reads != 1 {
		t.Fatalf("reader called %d times, want 1", reads)
	}

	// An empty version is not cached: the rollout may lack session_meta yet.
	emptyReads := 0
	empty := func(string) string { emptyReads++; return "" }
	if v := cache.Version("rollout-b", empty); v != "" {
		t.Fatalf("empty version = %q", v)
	}
	cache.Version("rollout-b", empty)
	if emptyReads != 2 {
		t.Fatalf("empty result cached; reader called %d times, want 2", emptyReads)
	}
}
