package store

import (
	"container/list"
	"sync"
	"sync/atomic"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// Unified bounded read-through cache for sidecar-derived values.
//
// Four read domains share one byte budget: member summaries, externalized
// evidence rows, cold-entry field projections, and quoted text. Keys carry the
// sidecar generation and each domain tracks its minimum valid generation so
// entries from a compacted generation are dropped atomically and stale late
// fills are discarded.
//
// The accounting unit is the decoded value size plus the id/key bytes and a
// fixed per-entry overhead that covers map nodes, list nodes, and key strings.
// The hard cap is strict: an insertion that would exceed the cap evicts least
// recently used entries until the charged bytes are at or below the cap. An
// entry larger than the whole cap is never retained and evicts any prior value
// stored under the same key.
const (
	// ServeReadCacheMaxBytes is the shared hard cap for every read domain.
	ServeReadCacheMaxBytes int64 = 12 * 1024 * 1024 // 12 MiB
	// readCacheEntryOverhead covers per-entry map/list node and bookkeeping bytes.
	readCacheEntryOverhead int64 = 64
)

// ReadCacheDomain identifies a value family sharing the unified budget.
type ReadCacheDomain string

const (
	ReadCacheMemberSummary ReadCacheDomain = "member_summary"
	ReadCacheEvidence      ReadCacheDomain = "evidence"
	ReadCacheColdFields    ReadCacheDomain = "cold_fields"
	ReadCacheQuotes        ReadCacheDomain = "quotes"
)

// ReadCacheStats is the exported byte/entry/eviction accounting snapshot.
// Metric names for the runtime log/exporter are serve_readcache_bytes,
// serve_readcache_entries, serve_readcache_evictions, serve_readcache_hits,
// and serve_readcache_misses (per domain labels).
type ReadCacheStats struct {
	Bytes     int64
	Entries   int64
	Hits      int64
	Misses    int64
	Evictions int64
}

type readCacheItem struct {
	key    string
	domain ReadCacheDomain
	gen    int
	id     string
	value  any
	bytes  int64
}

// serveReadCache is a concurrency-safe byte-billed LRU. It performs no disk or
// sidecar I/O under its own lock; sidecar readers insert decoded values while
// still holding their sidecar ioMu.RLock (lock order: ioMu -> readCache.mu).
type serveReadCache struct {
	mu       sync.Mutex
	maxBytes int64
	ll       *list.List // front = most recently used
	items    map[string]*list.Element
	minGen   map[ReadCacheDomain]int
	bytes    int64
	hits     atomic.Int64
	misses   atomic.Int64
	evicted  atomic.Int64
}

func newServeReadCache() *serveReadCache {
	return &serveReadCache{
		maxBytes: ServeReadCacheMaxBytes,
		ll:       list.New(),
		items:    make(map[string]*list.Element),
		minGen:   make(map[ReadCacheDomain]int),
	}
}

// readCacheKey builds the composite key. Generation is part of the key so a
// stale generation never collides with a freshly compacted one.
func readCacheKey(domain ReadCacheDomain, gen int, id string) string {
	return string(domain) + "\x00" + itoa(gen) + "\x00" + id
}

func itoa(n int) string {
	// Small local integer formatter avoiding an extra import in this hot path.
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// estimateReadCacheBytes charges the decoded value size, the id and domain key,
// and fixed bookkeeping overhead without reflection or fmt formatting.
func estimateReadCacheBytes(domain ReadCacheDomain, gen int, id string, value any) int64 {
	n := int64(len(id)) + int64(len(domain)) + int64(len(itoa(gen))) + readCacheEntryOverhead
	switch v := value.(type) {
	case nil:
	case string:
		n += int64(len(v)) + 16
	case []byte:
		n += int64(len(v)) + 24
	case []entry.Evidence:
		n += estimateEvidenceSliceBytes(v)
	case *entry.MemberSummary:
		n += estimateMemberSummaryBytes(v)
	case coldEntryFields:
		n += estimateColdEntryFieldsBytes(v)
	default:
		n += 128
	}
	if n < readCacheEntryOverhead {
		n = readCacheEntryOverhead
	}
	return n
}

func estimateStringSliceBytes(ss []string) int64 {
	if len(ss) == 0 {
		return 0
	}
	n := int64(24) + int64(len(ss))*16
	for _, s := range ss {
		n += int64(len(s))
	}
	return n
}

func estimateEvidenceBytes(ev entry.Evidence) int64 {
	// Fixed struct body (~256B on 64-bit) plus string backing bytes.
	return 256 +
		int64(len(ev.Source)) +
		int64(len(ev.Ref)) +
		int64(len(ev.Day)) +
		int64(len(ev.Speaker)) +
		int64(len(ev.Who)) +
		int64(len(ev.Role)) +
		int64(len(ev.Quote)) +
		int64(len(ev.QuoteRef)) +
		int64(len(ev.SessionClass)) +
		int64(len(ev.Authority)) +
		int64(len(ev.ReportedBy)) +
		int64(len(ev.Workspace)) +
		int64(len(ev.Space)) +
		int64(len(ev.SourceRev)) +
		int64(len(ev.Ch)) +
		int64(len(ev.Era)) +
		int64(len(ev.Note))
}

func estimateEvidenceSliceBytes(evs []entry.Evidence) int64 {
	n := int64(24)
	for i := range evs {
		n += estimateEvidenceBytes(evs[i])
	}
	return n
}

func estimateColdEntryFieldsBytes(f coldEntryFields) int64 {
	return 128 +
		estimateStringSliceBytes(f.activeDays) +
		estimateStringSliceBytes(f.observedUserWeeks) +
		estimateStringSliceBytes(f.observedSceneTypes) +
		int64(len(f.impactAction)) +
		int64(len(f.pitfall)) +
		int64(len(f.fix)) +
		int64(len(f.leverageHint))
}

func estimateMemberSummaryBytes(ms *entry.MemberSummary) int64 {
	if ms == nil {
		return 0
	}
	n := int64(256) +
		estimateStringSliceBytes(ms.BackfillCats) +
		int64(len(ms.BackfillSpace)) +
		estimateStringSliceBytes(ms.DeadMembers) +
		estimateStringSliceBytes(ms.GrandLineageIDs) +
		estimateStringSliceBytes(ms.DeadCounters)
	for i := range ms.PortraitQuotes {
		pq := &ms.PortraitQuotes[i]
		n += 96 + int64(len(pq.QuoteRef)+len(pq.Quote)+len(pq.Ref)+len(pq.Day)+len(pq.Source))
	}
	if ms.People != nil {
		n += 96 +
			estimateStringSliceBytes(ms.People.ReportedBy) +
			estimateStringSliceBytes(ms.People.FallbackSpeakers) +
			estimateEvidenceSliceBytes(ms.People.TailQuotes)
	}
	if ms.Overview != nil {
		ov := ms.Overview
		n += 128 +
			estimateStringSliceBytes(ov.CorrDays) +
			estimateStringSliceBytes(ov.CueDays) +
			estimateStringSliceBytes(ov.CorrRefs)
		for i := range ov.Sources {
			src := &ov.Sources[i]
			n += 64 + int64(len(src.Day)+len(src.Ref)+len(src.Group)+len(src.QuoteHash))
		}
		for i := range ov.Projects {
			n += 32 + int64(len(ov.Projects[i].Name)+len(ov.Projects[i].MinDay))
		}
		for i := range ov.People {
			n += 32 + int64(len(ov.People[i].Name)+len(ov.People[i].MinDay))
		}
	}
	if ms.Ledger != nil {
		ld := ms.Ledger
		n += 96
		for i := range ld.Leaves {
			lf := &ld.Leaves[i]
			n += 144 + int64(len(lf.Day)+len(lf.Ref)+len(lf.LeafID)+len(lf.SceneType)+len(lf.Domain)+len(lf.Workspace)+len(lf.QuoteRef)+len(lf.QuoteHash))
		}
		if ld.Hydrate != nil {
			h := ld.Hydrate
			n += 128 +
				estimateStringSliceBytes(h.Days) +
				estimateStringSliceBytes(h.Weeks) +
				estimateStringSliceBytes(h.Scenes) +
				estimateStringSliceBytes(h.Workspaces) +
				estimateStringSliceBytes(h.QuoteIDs) +
				estimateStringSliceBytes(h.DayPairs)
			for i := range h.DomainEvents {
				n += 32 + int64(len(h.DomainEvents[i].Key)+len(h.DomainEvents[i].Domain))
			}
		}
		for i := range ld.ClassCands {
			n += 32 + int64(len(ld.ClassCands[i].ID)+len(ld.ClassCands[i].Text))
		}
	}
	n += estimateColdClaimMembersBytes(ms.ColdClaims, 0)
	return n
}

func estimateColdClaimMembersBytes(members []entry.ColdClaimMember, depth int) int64 {
	if len(members) == 0 || depth > entry.ColdClaimsMaxDepth+2 {
		return 0
	}
	var n int64 = 24
	for i := range members {
		m := &members[i]
		n += 144 + int64(len(m.RefID)+len(m.ID)+len(m.HotRefID)+len(m.DeadCause))
		for j := range m.Groups {
			g := &m.Groups[j]
			n += 96 + int64(len(g.ID)+len(g.Sit)+len(g.Exc)) +
				estimateStringSliceBytes(g.SN) +
				int64(len(g.P))*48 +
				int64(len(g.U))*64
		}
		if m.Seed != nil {
			n += 96
		}
		if m.Fallback != nil {
			n += 96 + int64(len(m.Fallback.Reach)+len(m.Fallback.Horizon)) +
				int64(len(m.Fallback.Scopes))*48 +
				estimateEvidenceSliceBytes(m.Fallback.Evidence)
		}
		if len(m.Members) > 0 {
			n += estimateColdClaimMembersBytes(m.Members, depth+1)
		}
	}
	return n
}

// get returns a cached value and marks it recently used. A generation older
// than the domain's minimum valid generation or mismatched with the item is
// treated as a miss and removes any stale entry.
func (c *serveReadCache) get(domain ReadCacheDomain, gen int, id string) (any, bool) {
	if c == nil || id == "" {
		return nil, false
	}
	key := readCacheKey(domain, gen, id)
	c.mu.Lock()
	if gen < c.minGen[domain] {
		if el := c.items[key]; el != nil {
			c.removeLocked(el)
		}
		c.mu.Unlock()
		c.misses.Add(1)
		return nil, false
	}
	el := c.items[key]
	if el == nil {
		c.mu.Unlock()
		c.misses.Add(1)
		return nil, false
	}
	item := el.Value.(*readCacheItem)
	if item.gen != gen {
		c.removeLocked(el)
		c.mu.Unlock()
		c.misses.Add(1)
		return nil, false
	}
	c.ll.MoveToFront(el)
	v := item.value
	c.mu.Unlock()
	c.hits.Add(1)
	return v, true
}

// put inserts or replaces one value, then evicts least-recently-used entries
// until the total charged bytes are at or below the hard cap. Stale fills for
// generations older than minGen[domain] are dropped. An oversized value evicts
// any existing entry under the same key and is not retained.
func (c *serveReadCache) put(domain ReadCacheDomain, gen int, id string, value any) {
	if c == nil || id == "" || value == nil {
		return
	}
	charged := estimateReadCacheBytes(domain, gen, id, value)
	key := readCacheKey(domain, gen, id)
	c.mu.Lock()
	defer c.mu.Unlock()
	if gen < c.minGen[domain] {
		return
	}
	if charged > c.maxBytes {
		// A single value larger than the whole budget must not pin the cache,
		// and any prior smaller entry under the same key must be removed so
		// readers never observe stale data.
		if el := c.items[key]; el != nil {
			c.removeLocked(el)
		}
		return
	}
	if el := c.items[key]; el != nil {
		old := el.Value.(*readCacheItem)
		c.bytes -= old.bytes
		old.value = value
		old.bytes = charged
		old.gen = gen
		c.bytes += charged
		c.ll.MoveToFront(el)
	} else {
		item := &readCacheItem{key: key, domain: domain, gen: gen, id: id, value: value, bytes: charged}
		el := c.ll.PushFront(item)
		c.items[key] = el
		c.bytes += charged
	}
	for c.bytes > c.maxBytes && c.ll.Len() > 0 {
		oldest := c.ll.Back()
		if oldest == nil {
			break
		}
		c.removeLocked(oldest)
		c.evicted.Add(1)
	}
}

// evict removes cached entries for the specified ids within (domain, gen).
// Called after an in-place same-generation append commits updated or deleted
// sidecar records.
func (c *serveReadCache) evict(domain ReadCacheDomain, gen int, ids ...string) {
	if c == nil || len(ids) == 0 {
		return
	}
	c.mu.Lock()
	for _, id := range ids {
		if id == "" {
			continue
		}
		key := readCacheKey(domain, gen, id)
		if el := c.items[key]; el != nil {
			c.removeLocked(el)
		}
	}
	c.mu.Unlock()
}

// removeLocked deletes an element and its charged bytes. Caller holds c.mu.
func (c *serveReadCache) removeLocked(el *list.Element) {
	item := el.Value.(*readCacheItem)
	c.ll.Remove(el)
	delete(c.items, item.key)
	c.bytes -= item.bytes
	if c.bytes < 0 {
		c.bytes = 0
	}
}

// resetDomain drops every entry of one sidecar domain and advances its minimum
// valid generation to newGen (when newGen > current minGen) so concurrent fills
// from superseded generations are discarded.
func (c *serveReadCache) resetDomain(domain ReadCacheDomain, newGen int) int64 {
	if c == nil {
		return 0
	}
	var dropped int64
	c.mu.Lock()
	if newGen > c.minGen[domain] {
		c.minGen[domain] = newGen
	}
	for el := c.ll.Back(); el != nil; {
		prev := el.Prev()
		item := el.Value.(*readCacheItem)
		if item.domain == domain {
			dropped += item.bytes
			c.removeLocked(el)
		}
		el = prev
	}
	c.mu.Unlock()
	return dropped
}

// trimToBytes evicts oldest entries until charged bytes are at most target.
// Used by memory-pressure handling; target <= 0 clears the cache.
func (c *serveReadCache) trimToBytes(target int64) {
	if c == nil {
		return
	}
	c.mu.Lock()
	for c.bytes > target && c.ll.Len() > 0 {
		oldest := c.ll.Back()
		if oldest == nil {
			break
		}
		c.removeLocked(oldest)
		c.evicted.Add(1)
	}
	c.mu.Unlock()
}

// ShrinkForPressure halves the resident byte budget occupancy, giving the
// runtime room before an explicit reclaim cycle.
func (c *serveReadCache) ShrinkForPressure() {
	if c == nil {
		return
	}
	c.mu.Lock()
	target := c.bytes / 2
	c.mu.Unlock()
	c.trimToBytes(target)
}

// Stats returns an immutable snapshot of accounting counters.
func (c *serveReadCache) Stats() ReadCacheStats {
	if c == nil {
		return ReadCacheStats{}
	}
	c.mu.Lock()
	bytes := c.bytes
	entries := len(c.items)
	c.mu.Unlock()
	return ReadCacheStats{
		Bytes:     bytes,
		Entries:   int64(entries),
		Hits:      c.hits.Load(),
		Misses:    c.misses.Load(),
		Evictions: c.evicted.Load(),
	}
}

// ServeReadCacheStats reports the shared read cache counters for the state.
// A nil cache reports zeros; callers never need to allocate one just to observe.
func (s *State) ServeReadCacheStats() ReadCacheStats {
	if s == nil || s.readCache == nil {
		return ReadCacheStats{}
	}
	return s.readCache.Stats()
}

// ensureReadCacheLocked initializes s.readCache when missing and binds it to
// every attached sidecar. Callers must hold exclusive access to s (such as
// Store.mu or single-goroutine State.init).
func (s *State) ensureReadCacheLocked() *serveReadCache {
	if s == nil {
		return nil
	}
	if s.readCache == nil {
		s.readCache = newServeReadCache()
	}
	s.wireReadCacheToSidecars()
	return s.readCache
}

// wireReadCacheToSidecars attaches the shared byte budget to every sidecar
// reachable from this state using atomic pointer stores so concurrent sidecar
// writers and readers never race on the cache pointer.
func (s *State) wireReadCacheToSidecars() {
	if s == nil || s.readCache == nil {
		return
	}
	if s.evSidecar != nil {
		s.evSidecar.attachReadCache(s.readCache)
	}
	if s.hotSidecar != nil {
		s.hotSidecar.attachReadCache(s.readCache)
	}
	if s.msSidecar != nil {
		s.msSidecar.attachReadCache(s.readCache)
	}
	if s.quotes != nil {
		s.quotes.attachReadCache(s.readCache)
	}
}

func (s *State) readCacheGet(domain ReadCacheDomain, gen int, id string) (any, bool) {
	if s == nil || s.readCache == nil {
		return nil, false
	}
	return s.readCache.get(domain, gen, id)
}

// readCacheResetDomain drops one domain's entries (generation replacement).
func (s *State) readCacheResetDomain(domain ReadCacheDomain, newGen int) {
	if s == nil || s.readCache == nil {
		return
	}
	s.readCache.resetDomain(domain, newGen)
}
