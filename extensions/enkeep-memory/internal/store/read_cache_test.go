package store

import (
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// TestReadCacheByteCapIsStrict verifies the shared 12 MiB budget across all
// domains: every insertion sequence leaves charged bytes at or below the hard
// cap and eviction actually happens, regardless of entry count.
func TestReadCacheByteCapIsStrict(t *testing.T) {
	c := newServeReadCache()
	if c.maxBytes != ServeReadCacheMaxBytes || ServeReadCacheMaxBytes != 12*1024*1024 {
		t.Fatalf("hard cap = %d, want 12 MiB", ServeReadCacheMaxBytes)
	}

	const big = 4 * 1024
	domains := []ReadCacheDomain{ReadCacheMemberSummary, ReadCacheEvidence, ReadCacheColdFields, ReadCacheQuotes}
	for i := 0; i < 4000; i++ {
		domain := domains[i%len(domains)]
		id := "synth-id-" + strings.Repeat("a", 16) + "-" + itoa(i)
		c.put(domain, 3, id, strings.Repeat("x", big))
		if got := c.Stats().Bytes; got > ServeReadCacheMaxBytes {
			t.Fatalf("bytes %d exceed cap %d after insert %d", got, ServeReadCacheMaxBytes, i)
		}
	}
	st := c.Stats()
	if st.Evictions == 0 {
		t.Fatal("expected LRU evictions under a 12 MiB budget")
	}
	if st.Bytes > ServeReadCacheMaxBytes {
		t.Fatalf("final bytes %d exceed cap", st.Bytes)
	}
	if st.Entries > 4000 {
		t.Fatalf("entries %d > inserted", st.Entries)
	}

	// A single oversized value must never be retained and must not break the cap.
	before := c.Stats()
	c.put(ReadCacheQuotes, 3, "huge", strings.Repeat("y", int(ServeReadCacheMaxBytes)+1024))
	after := c.Stats()
	if after.Bytes > ServeReadCacheMaxBytes {
		t.Fatalf("oversized insert pushed bytes to %d", after.Bytes)
	}
	if after.Entries != before.Entries {
		t.Fatal("oversized value was retained")
	}
}

// TestReadCacheOversizedPutEvictsStaleKey verifies replacing a cached key with
// an oversized value removes the previous entry instead of serving stale data.
func TestReadCacheOversizedPutEvictsStaleKey(t *testing.T) {
	c := newServeReadCache()
	c.put(ReadCacheQuotes, 2, "q-grow", "small-initial-quote")
	if v, ok := c.get(ReadCacheQuotes, 2, "q-grow"); !ok || v != "small-initial-quote" {
		t.Fatalf("initial cached quote missing: %v %v", v, ok)
	}
	c.put(ReadCacheQuotes, 2, "q-grow", strings.Repeat("z", int(ServeReadCacheMaxBytes)+64))
	if _, ok := c.get(ReadCacheQuotes, 2, "q-grow"); ok {
		t.Fatal("oversized update left stale prior entry in cache")
	}
	if st := c.Stats(); st.Entries != 0 || st.Bytes != 0 {
		t.Fatalf("cache not empty after oversized eviction: %+v", st)
	}
}

// TestReadCacheKeyIncludesGenerationAndResetDropsDomain verifies generation is
// part of the key, domain reset drops old entries and advances minGen so late
// fills from older generations are discarded while other domains survive.
func TestReadCacheKeyIncludesGenerationAndResetDropsDomain(t *testing.T) {
	c := newServeReadCache()
	c.put(ReadCacheEvidence, 1, "e1", strings.Repeat("e", 1024))
	c.put(ReadCacheEvidence, 2, "e1", strings.Repeat("f", 1024))
	c.put(ReadCacheQuotes, 1, "q1", strings.Repeat("q", 1024))

	if _, ok := c.get(ReadCacheEvidence, 1, "e1"); !ok {
		t.Fatal("generation 1 entry missing before reset")
	}
	if _, ok := c.get(ReadCacheEvidence, 2, "e1"); !ok {
		t.Fatal("generation 2 entry missing")
	}
	dropped := c.resetDomain(ReadCacheEvidence, 3)
	if dropped <= 0 {
		t.Fatal("resetDomain should report dropped bytes")
	}
	if _, ok := c.get(ReadCacheEvidence, 1, "e1"); ok {
		t.Fatal("old generation entry survived domain reset")
	}
	if _, ok := c.get(ReadCacheQuotes, 1, "q1"); !ok {
		t.Fatal("unrelated quote domain was dropped")
	}

	// Late fill from superseded generation 2 must be dropped (no ghost bytes).
	bytesBefore := c.Stats().Bytes
	c.put(ReadCacheEvidence, 2, "e-late", strings.Repeat("g", 2048))
	if _, ok := c.get(ReadCacheEvidence, 2, "e-late"); ok {
		t.Fatal("stale generation fill was accepted after resetDomain")
	}
	if c.Stats().Bytes != bytesBefore {
		t.Fatalf("stale generation fill charged ghost bytes: %d -> %d", bytesBefore, c.Stats().Bytes)
	}
	// Current generation 3 fills normally.
	c.put(ReadCacheEvidence, 3, "e-cur", strings.Repeat("h", 512))
	if _, ok := c.get(ReadCacheEvidence, 3, "e-cur"); !ok {
		t.Fatal("current generation fill was rejected")
	}
	if n := c.resetDomain(ReadCacheColdFields, 1); n != 0 {
		t.Fatalf("reset of empty domain dropped %d bytes", n)
	}
}

// TestReadCacheEvictByID verifies targeted same-generation eviction removes
// only the specified ids while leaving sibling keys cached.
func TestReadCacheEvictByID(t *testing.T) {
	c := newServeReadCache()
	c.put(ReadCacheColdFields, 4, "id-1", coldEntryFields{pitfall: "old-1"})
	c.put(ReadCacheColdFields, 4, "id-2", coldEntryFields{pitfall: "old-2"})
	c.put(ReadCacheColdFields, 4, "id-3", coldEntryFields{pitfall: "keep-3"})

	c.evict(ReadCacheColdFields, 4, "id-1", "id-2")
	if _, ok := c.get(ReadCacheColdFields, 4, "id-1"); ok {
		t.Fatal("evicted id-1 remained cached")
	}
	if _, ok := c.get(ReadCacheColdFields, 4, "id-2"); ok {
		t.Fatal("evicted id-2 remained cached")
	}
	if v, ok := c.get(ReadCacheColdFields, 4, "id-3"); !ok || v.(coldEntryFields).pitfall != "keep-3" {
		t.Fatalf("unrelated id-3 affected by eviction: %v %v", v, ok)
	}
}

// TestReadCacheEstimateChargesDomainTypes locks the zero-reflection accounting
// across all four domain payload shapes.
func TestReadCacheEstimateChargesDomainTypes(t *testing.T) {
	base := estimateReadCacheBytes(ReadCacheQuotes, 7, "id", "")
	withQuote := estimateReadCacheBytes(ReadCacheQuotes, 7, "id", strings.Repeat("v", 500))
	if withQuote < base+500 {
		t.Fatalf("quote value bytes not charged: base=%d withQuote=%d", base, withQuote)
	}
	withLongID := estimateReadCacheBytes(ReadCacheQuotes, 7, strings.Repeat("i", 200), "")
	if withLongID <= base {
		t.Fatal("id bytes not charged")
	}

	evSmall := estimateReadCacheBytes(ReadCacheEvidence, 1, "e", []entry.Evidence{{Quote: "a"}})
	evLarge := estimateReadCacheBytes(ReadCacheEvidence, 1, "e", []entry.Evidence{{Quote: strings.Repeat("q", 1024)}, {Quote: strings.Repeat("r", 1024)}})
	if evLarge <= evSmall+1500 {
		t.Fatalf("evidence bytes not scaled: small=%d large=%d", evSmall, evLarge)
	}

	cfSmall := estimateReadCacheBytes(ReadCacheColdFields, 1, "c", coldEntryFields{})
	cfLarge := estimateReadCacheBytes(ReadCacheColdFields, 1, "c", coldEntryFields{
		activeDays:   []string{"2026-12-01", "2026-12-02"},
		impactAction: strings.Repeat("a", 512),
		pitfall:      strings.Repeat("p", 512),
	})
	if cfLarge <= cfSmall+1000 {
		t.Fatalf("coldEntryFields bytes not scaled: small=%d large=%d", cfSmall, cfLarge)
	}

	msSmall := estimateReadCacheBytes(ReadCacheMemberSummary, 1, "m", &entry.MemberSummary{})
	msLarge := estimateReadCacheBytes(ReadCacheMemberSummary, 1, "m", &entry.MemberSummary{
		DeadMembers: []string{strings.Repeat("d", 512)},
		People:      &entry.MemberPeopleSummary{ReportedBy: []string{strings.Repeat("r", 512)}},
	})
	if msLarge <= msSmall+1000 {
		t.Fatalf("MemberSummary bytes not scaled: small=%d large=%d", msSmall, msLarge)
	}
}

// TestReadCacheShrinkForPressure halves occupancy and never exceeds the cap.
func TestReadCacheShrinkForPressure(t *testing.T) {
	c := newServeReadCache()
	for i := 0; i < 2000; i++ {
		c.put(ReadCacheMemberSummary, 1, "m"+itoa(i), strings.Repeat("m", 4096))
	}
	before := c.Stats().Bytes
	if before == 0 || before > ServeReadCacheMaxBytes {
		t.Fatalf("unexpected pre-shrink bytes %d", before)
	}
	c.ShrinkForPressure()
	after := c.Stats().Bytes
	if after >= before {
		t.Fatalf("pressure shrink did not reduce bytes: before=%d after=%d", before, after)
	}
	if after > ServeReadCacheMaxBytes {
		t.Fatalf("bytes %d exceed cap after shrink", after)
	}
}

// TestReadCacheNilSafe ensures nil hubs are no-ops for direct callers.
func TestReadCacheNilSafe(t *testing.T) {
	var c *serveReadCache
	c.put(ReadCacheQuotes, 1, "x", "y")
	if _, ok := c.get(ReadCacheQuotes, 1, "x"); ok {
		t.Fatal("nil cache returned a value")
	}
	c.evict(ReadCacheQuotes, 1, "x")
	c.resetDomain(ReadCacheQuotes, 2)
	c.ShrinkForPressure()
	if c.Stats().Bytes != 0 {
		t.Fatal("nil stats non-zero")
	}
}
