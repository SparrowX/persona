package usagequota

import (
	"testing"
	"time"
)

func TestAgyWrapperMemoryIdentityTTLAndFailure(t *testing.T) {
	m := NewAgyWrapperMemory()
	now := time.Unix(1_700_000_000, 0)

	if _, ok := m.identity("k", now, time.Hour, time.Hour); ok {
		t.Fatal("missing identity must not be fresh")
	}
	id := AgyIdentity{Name: "a@example.com", Plan: "Pro", AccountKey: "k"}
	m.StoreIdentity("k", id, true, now)
	if got, ok := m.identity("k", now.Add(59*time.Minute), time.Hour, time.Hour); !ok || got != id {
		t.Fatalf("fresh identity not returned: %+v ok=%v", got, ok)
	}
	if _, ok := m.identity("k", now.Add(61*time.Minute), time.Hour, time.Hour); ok {
		t.Fatal("expired identity must not be fresh")
	}

	// A failed read stores the zero identity and stays fresh for the shorter retry TTL.
	m.StoreIdentity("bad", id, false, now)
	if got, ok := m.identity("bad", now.Add(20*time.Minute), 6*time.Hour, 30*time.Minute); !ok || got != (AgyIdentity{}) {
		t.Fatalf("failed read should be anonymous and fresh: %+v ok=%v", got, ok)
	}
	if _, ok := m.identity("bad", now.Add(31*time.Minute), 6*time.Hour, 30*time.Minute); ok {
		t.Fatal("failed identity past retry TTL must be stale")
	}

	m.InvalidateIdentity("k")
	if _, ok := m.identity("k", now, time.Hour, time.Hour); ok {
		t.Fatal("invalidated identity must be gone")
	}
}

func TestAgyWrapperMemoryCLIUnsupportedRetry(t *testing.T) {
	m := NewAgyWrapperMemory()
	now := time.Unix(1_700_000_000, 0)
	if !m.cliSupported("k", now) {
		t.Fatal("unknown capability defaults to supported")
	}
	m.markCLIUnsupported("k", now, 24*time.Hour)
	if m.cliSupported("k", now.Add(23*time.Hour)) {
		t.Fatal("must stay unsupported within retry window")
	}
	if !m.cliSupported("k", now.Add(24*time.Hour+time.Second)) {
		t.Fatal("must become supported again after retry")
	}
}

func TestAgyWrapperMemoryReset(t *testing.T) {
	m := NewAgyWrapperMemory()
	now := time.Unix(1_700_000_000, 0)
	m.StoreIdentity("k", AgyIdentity{Name: "a"}, true, now)
	m.markCLIUnsupported("k", now, time.Hour)
	m.Learn("k", "/tmp/gemini")
	m.reset()
	if _, ok := m.identity("k", now, time.Hour, time.Hour); ok {
		t.Fatal("reset must clear identities")
	}
	if !m.cliSupported("k", now) {
		t.Fatal("reset must clear CLI capability")
	}
	if m.gemini("k") != "" {
		t.Fatal("reset must clear learned directories")
	}
}
