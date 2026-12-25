package memsrc

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func synthPoolState(id, text string) *store.State {
	return &store.State{
		Entries: map[string]*entry.Entry{
			id: {
				ID: id, Facet: entry.Interaction, Grain: entry.Action, Type: "rule",
				Status: entry.Stable, Origin: entry.Behavior,
				Text: text, First: "2026-12-01", Last: "2026-12-20", Count: 2,
				Evidence: []entry.Evidence{{Source: entry.SrcChat, Ref: "chats/synth-1", Day: "2026-12-20", N: 1, Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement}},
			},
		},
	}
}

// TestPoolBaseCacheSingleSlotAndClear exercises real PageWith/HubPageWith builds
// to verify the pool base cache retains at most one live base across snapshot
// switches and key changes, and ClearPagePoolCache immediately drops state and bases.
func TestPoolBaseCacheSingleSlotAndClear(t *testing.T) {
	if maxPoolBaseCache != 1 {
		t.Fatalf("maxPoolBaseCache = %d, want 1", maxPoolBaseCache)
	}
	ClearPagePoolCache()
	defer ClearPagePoolCache()

	st1 := synthPoolState("e-snap-1", "Synthetic first snapshot rule")
	if _, _, err := PageWith(st1, nil, nil, Params{Contribution: "memory", Limit: 20}); err != nil {
		t.Fatalf("PageWith st1: %v", err)
	}
	pagePoolCache.mu.RLock()
	if pagePoolCache.st != st1 || len(pagePoolCache.bases) != 1 {
		st, n := pagePoolCache.st, len(pagePoolCache.bases)
		pagePoolCache.mu.RUnlock()
		t.Fatalf("after first build: st=%p (want %p), bases=%d (want 1)", st, st1, n)
	}
	base1 := pagePoolCache.bases[0].base
	pagePoolCache.mu.RUnlock()

	// Different cache key on the same snapshot replaces the single base slot instead of stacking.
	if _, _, err := HubPageWith(st1, nil, nil, Params{Contribution: "memory", Limit: 20}); err != nil {
		t.Fatalf("HubPageWith st1: %v", err)
	}
	pagePoolCache.mu.RLock()
	if pagePoolCache.st != st1 || len(pagePoolCache.bases) != 1 {
		n := len(pagePoolCache.bases)
		pagePoolCache.mu.RUnlock()
		t.Fatalf("same-state key switch stacked bases: len=%d, want 1", n)
	}
	if pagePoolCache.bases[0].base == base1 {
		pagePoolCache.mu.RUnlock()
		t.Fatal("same-state key switch did not replace cached base")
	}
	pagePoolCache.mu.RUnlock()

	// Switching to a new snapshot replaces st and drops the prior snapshot's bases.
	st2 := synthPoolState("e-snap-2", "Synthetic second snapshot rule")
	if _, _, err := PageWith(st2, nil, nil, Params{Contribution: "memory", Limit: 20}); err != nil {
		t.Fatalf("PageWith st2: %v", err)
	}
	pagePoolCache.mu.RLock()
	if pagePoolCache.st != st2 || len(pagePoolCache.bases) != 1 {
		st, n := pagePoolCache.st, len(pagePoolCache.bases)
		pagePoolCache.mu.RUnlock()
		t.Fatalf("after snapshot switch: st=%p (want %p), bases=%d (want 1)", st, st2, n)
	}
	pagePoolCache.mu.RUnlock()

	ClearPagePoolCache()
	pagePoolCache.mu.RLock()
	defer pagePoolCache.mu.RUnlock()
	if pagePoolCache.st != nil {
		t.Fatal("state pointer not released after clear")
	}
	if len(pagePoolCache.bases) != 0 {
		t.Fatalf("bases not released: %d", len(pagePoolCache.bases))
	}
}
