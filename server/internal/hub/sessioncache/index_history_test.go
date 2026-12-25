package sessioncache

import (
	"context"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"
)

// #36257: an index read observes a generation the bypassing index path has not pushed to the hot tail.
// The cache must forget that tail so a following newest-page read cannot keep naming the old history.
func TestObserveIndexHistoryFencesMismatchedTail(t *testing.T) {
	k := NewKey("m1", "s1")
	s := NewSession(true, false, false, 1)
	c := &Cache{}
	c.Store(k, s, Query{}, latestPage("history-a", false, userItem(1, "hello")))

	ticket := c.BeginRead(k)
	answer := c.ObserveIndexHistory(k, s, "history-b")
	if answer != AnswerNotCacheable {
		t.Fatalf("answer = %v, want not-cacheable label", answer)
	}
	if _, ok := c.Lookup(k, s, Query{}); ok {
		t.Fatal("cached tail still served after index observed a different history")
	}
	if c.TicketValid(k, ticket) {
		t.Fatal("in-flight read ticket survived a history mismatch")
	}

	// The next page read stores the node's fresh generation and serves it.
	c.Store(k, s, Query{}, latestPage("history-b", false, userItem(2, "fresh")))
	p, ok := c.Lookup(k, s, Query{})
	if !ok {
		t.Fatal("fresh tail was not served after the fence")
	}
	if p.History() != "history-b" {
		t.Fatalf("served history = %q, want history-b", p.History())
	}
}

func TestObserveIndexHistoryEqualKeepsTail(t *testing.T) {
	k := NewKey("m1", "s1")
	s := NewSession(true, false, false, 1)
	c := &Cache{}
	c.Store(k, s, Query{}, latestPage("history-a", false, userItem(1, "hello")))

	c.ObserveIndexHistory(k, s, "history-a")
	if _, ok := c.Lookup(k, s, Query{}); !ok {
		t.Fatal("equal history observation must not evict the cached tail")
	}

	// An empty observation carries no generation and changes nothing.
	c.ObserveIndexHistory(k, s, "")
	if _, ok := c.Lookup(k, s, Query{}); !ok {
		t.Fatal("empty history observation must not evict the cached tail")
	}
}

func TestObserveIndexHistoryIgnoresAssistantAndDeleted(t *testing.T) {
	k := NewKey("m1", "s1")
	assistant := NewSession(true, true, false, 1)
	deleted := NewSession(true, false, true, 1)
	c := &Cache{}
	// Assistant/deleted sessions are never stored; the observation is a safe no-op.
	if got := c.ObserveIndexHistory(k, assistant, "h2"); got != AnswerNotCacheable {
		t.Fatalf("assistant answer = %v, want not-cacheable", got)
	}
	if got := c.ObserveIndexHistory(k, deleted, "h2"); got != AnswerNotCacheable {
		t.Fatalf("deleted answer = %v, want not-cacheable", got)
	}
}

// The history fence invariant over arbitrary generation sequences: after an index observation of a
// generation different from the cached tail, Answer must never return that tail again until a new
// page is stored. Equal observations preserve the entry.
func TestRapidObserveIndexHistoryFence(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		k := NewKey("m", "s")
		s := NewSession(true, false, false, 1)
		generations := rapid.SliceOfN(rapid.StringMatching(`h-[a-z0-9]{1,4}`), 2, 6).Draw(rt, "generations")
		c := &Cache{}

		cached := generations[0]
		c.Store(k, s, Query{}, latestPage(cached, false, userItem(1, "q")))

		for _, observed := range generations[1:] {
			c.ObserveIndexHistory(k, s, observed)
			if observed != cached {
				if p, ok := c.Lookup(k, s, Query{}); ok && p.History() == cached {
					rt.Fatalf("stale cached history %q served after index observed %q", cached, observed)
				}
				// A fresh node read is the only way back, and it stores the observed generation.
				c.Store(k, s, Query{}, latestPage(observed, false, userItem(1, "q")))
				cached = observed
			} else if p, ok := c.Lookup(k, s, Query{}); !ok || p.History() != cached {
				rt.Fatalf("equal observation %q evicted or changed the tail", cached)
			}
		}
	})
}

// A latest-page read can already be in flight when the index observes a newer generation while the
// entry is still absent. The observation must fence the old ticket and partition new reads into a
// fresh singleflight, so the stale generation cannot repopulate the tail or be joined by later readers.
func TestObserveIndexHistoryFencesInFlightReadOnMiss(t *testing.T) {
	var c Cache
	k := keyOf("m", "s")
	session := Session{listed: true, rev: 1}

	// Ticket minted before the observation stands in for the in-flight read's fence epoch.
	pre := c.BeginRead(k)

	var calls atomic.Int32
	release := make(chan struct{})
	read := func(ctx context.Context) (Page, error) {
		n := calls.Add(1)
		<-release
		if n == 1 {
			return latestPage("h-old", false, assistantItem(1, "old")), nil
		}
		return latestPage("h-new", false, assistantItem(2, "new")), nil
	}

	firstOut := make(chan answer, 1)
	go func() {
		p, err := c.Read(context.Background(), k, session, Query{}, read)
		firstOut <- answer{p, err}
	}()
	waitFor(t, "the first latest-page read to start", func() bool { return calls.Load() == 1 })

	if _, ok := c.Lookup(k, session, Query{}); ok {
		t.Fatal("test setup must start from a cache miss")
	}
	c.ObserveIndexHistory(k, session, "h-new")
	if c.TicketValid(k, pre) {
		t.Fatal("a cache-miss index observation must fence pre-existing read tickets")
	}

	secondOut := make(chan answer, 1)
	go func() {
		p, err := c.Read(context.Background(), k, session, Query{}, read)
		secondOut <- answer{p, err}
	}()
	// A reader arriving after the observation must start a fresh flight instead of joining the stale one.
	waitFor(t, "a fresh flight after the index observation", func() bool { return calls.Load() == 2 })

	close(release)
	for name, out := range map[string]<-chan answer{"first": firstOut, "second": secondOut} {
		res := <-out
		if res.err != nil {
			t.Fatalf("%s read failed: %v", name, res.err)
		}
	}

	p, ok := c.Lookup(k, session, Query{})
	if !ok {
		t.Fatal("the new generation read must populate the tail")
	}
	if p.History() != "h-new" {
		t.Fatalf("stale in-flight read repopulated the tail with %q", p.History())
	}
}

// Cache-miss observations interleaved with stores, tickets and lookups must keep the fence epoch and
// the served entry consistent: a miss or a differing generation bumps the fence and hides the entry;
// an equal generation keeps both.
func TestRapidObserveIndexHistoryMissInterleavings(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var c Cache
		k := keyOf("m", "s")
		session := Session{listed: true, rev: 1}
		histories := rapid.SliceOfN(rapid.StringMatching(`h-[a-z0-9]{1,6}`), 2, 6).Draw(rt, "histories")

		hasEntry := false
		entryHistory := ""
		var tickets []Ticket

		for i := 0; i < 32; i++ {
			switch rapid.IntRange(0, 2).Draw(rt, "op") {
			case 0: // mint a read ticket
				tickets = append(tickets, c.BeginRead(k))
			case 1: // store a newest page
				h := histories[rapid.IntRange(0, len(histories)-1).Draw(rt, "h")]
				c.Store(k, session, Query{}, latestPage(h, false, userItem(1, "q")))
				hasEntry, entryHistory = true, h
			default: // index observation
				h := histories[rapid.IntRange(0, len(histories)-1).Draw(rt, "h")]
				before := c.fenceEpochLocked(k)
				c.ObserveIndexHistory(k, session, h)
				after := c.fenceEpochLocked(k)

				if !hasEntry || entryHistory != h {
					if after != before+1 {
						rt.Fatalf("observation of %q with entry=%v (%q) must bump fence %d->%d",
							h, hasEntry, entryHistory, before, after)
					}
					for _, tk := range tickets {
						if c.TicketValid(k, tk) {
							rt.Fatal("a pre-observation ticket survived a generation fence")
						}
					}
					hasEntry = false
					if _, ok := c.Lookup(k, session, Query{}); ok {
						rt.Fatal("fenced generation must not remain served")
					}
				} else {
					if after != before {
						rt.Fatalf("equal history %q must not bump the fence", h)
					}
					p, ok := c.Lookup(k, session, Query{})
					if !ok || p.History() != h {
						rt.Fatalf("equal observation must keep serving %q", h)
					}
				}
			}
		}
	})
}
