package sessioncache

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/proto"
)

// chatRecord is a chat as its computer keeps it: lines at the event that first wrote them. Some records write a line
// again where it stands (an Orca chat's call when it ends), which is a later event; the others only add.
type chatRecord struct {
	events int
	lines  []recordLine
}

type recordLine struct{ place, last, version int } // the events that wrote it first and last

func (r *chatRecord) items(keep func(recordLine) bool) (items []proto.Item) {
	for _, l := range r.lines {
		if !keep(l) {
			continue
		}
		it := assistantItem(l.place, "version "+strconv.Itoa(l.version))
		if l.place%3 == 0 {
			it = userItem(l.place, "version "+strconv.Itoa(l.version))
		}
		items = append(items, it)
	}
	return items
}

// before is the page of the newest limit items before a place, and whether there are more before it.
func (r *chatRecord) before(place, limit int) ([]proto.Item, bool) {
	all := r.items(func(l recordLine) bool { return l.place < place })
	start := max(len(all)-limit, 0)
	return all[start:], start > 0
}

// Whatever the cache was given of a chat, pages from its end or on from any place and pushes, and however often lines were
// written again in between, a page it serves is the page the computer itself would give: every line of it, as it is now, with
// none left out between two others.
func TestRapidServedPagesAreInOnePiece(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var c Cache
		k, r := keyOf("m", "s"), &chatRecord{}
		again := rapid.Bool().Draw(t, "lines are written again")
		session := func() Session { return Session{listed: true, rev: int64(r.events)} } // every event moves the chat's rev
		page := func(items []proto.Item, more bool) Page {
			p := Page{items: items, hasMore: more, span: Span{history: "h", toSeq: ptr(r.events)}}
			if again { // such a computer wants to be asked for every catch-up (docs/integrations/orca.md)
				p.committedToSeq = ptr(r.events)
			}
			return p
		}
		same := func(t *rapid.T, q Query, got, want []proto.Item) {
			t.Helper()
			lines := func(items []proto.Item) (out []string) {
				for _, it := range items {
					out = append(out, fmt.Sprint(it.Seq, " ", it.Text))
				}
				return out
			}
			if !slices.Equal(lines(got), lines(want)) {
				t.Fatalf("%+v\n served %q\nthe chat has %q", q, lines(got), lines(want))
			}
		}
		// asked: an app, or somebody through the hub's API, asks for pages before the chat goes on.
		asked := func(t *rapid.T) {
			for range 3 {
				q := Query{limit: rapid.IntRange(1, 8).Draw(t, "limit")}
				place := r.events + 1
				if r.events > 0 && rapid.Bool().Draw(t, "an older one") {
					q.beforeSeq = rapid.IntRange(1, r.events+1).Draw(t, "before")
					place = q.beforeSeq
				}
				got, ok := c.Lookup(k, session(), q)
				if !ok {
					continue
				}
				want, more := r.before(place, q.limit)
				if same(t, q, got.Items(), want); more && !got.HasMore() {
					t.Fatalf("%+v: served as the chat's start, with lines before it", q)
				}
			}
			q := Query{after: true, afterSeq: rapid.IntRange(0, r.events).Draw(t, "after")}
			if got, ok := c.Lookup(k, session(), q); ok {
				same(t, q, got.Items(), r.items(func(l recordLine) bool { return l.last > q.afterSeq }))
			}
		}
		t.Repeat(map[string]func(*rapid.T){
			"the chat goes on": func(t *rapid.T) {
				for range rapid.IntRange(1, 4).Draw(t, "events") {
					r.events++
					if again && len(r.lines) > 0 && rapid.Bool().Draw(t, "a line again") {
						l := &r.lines[rapid.IntRange(0, len(r.lines)-1).Draw(t, "which")]
						l.version, l.last = l.version+1, r.events
						continue
					}
					r.lines = append(r.lines, recordLine{place: r.events, last: r.events})
				}
			},
			"its newest page is read": func(t *rapid.T) {
				q := Query{limit: rapid.IntRange(1, 6).Draw(t, "limit")}
				items, more := r.before(r.events+1, q.limit)
				c.Store(k, session(), q, page(items, more))
				asked(t)
			},
			"what happened since is read": func(t *rapid.T) {
				q := Query{after: true, afterSeq: rapid.IntRange(0, r.events).Draw(t, "after")}
				items := r.items(func(l recordLine) bool { return l.last > q.afterSeq })
				slices.SortFunc(items, func(a, b proto.Item) int { return cmp.Compare(a.Seq, b.Seq) })
				p := page(items, false)
				p.span.fromSeq = ptr(q.afterSeq)
				c.Store(k, session(), q, p)
				asked(t)
			},
			"what happened since is pushed": func(t *rapid.T) {
				from := rapid.IntRange(0, r.events).Draw(t, "after")
				var committed *int
				if again {
					committed = ptr(r.events)
				}
				c.ApplyPushFrame(k, session(), Span{history: "h", fromSeq: &from, toSeq: ptr(r.events)}, false, false, committed,
					r.items(func(l recordLine) bool { return l.last > from }))
				asked(t)
			},
		})
	})
}
