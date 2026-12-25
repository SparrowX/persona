package durablehistory

// Randomized rapid property tests for durable history: committed-watermark
// bounds, quiet coverage and quiet-book state, quiet scan filtering and sweep
// budget, delta helpers, page taking/encoding, and incremental catch-up
// monotonic floor / pagination invariants.
//
// Expected values come from independent declarative oracles in this file.
// Deterministic witnesses reach every branch first; rapid.Check explores
// bounded random inputs and hit counters fail closed on uncovered branches.

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/histguard"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logread"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

type rapidDHHits map[string]int

func (h rapidDHHits) hit(name string) { h[name]++ }

func (h rapidDHHits) require(tb rapidDHTB, names ...string) {
	tb.Helper()
	for _, name := range names {
		if h[name] == 0 {
			tb.Fatalf("branch %q was never reached (hits=%v)", name, map[string]int(h))
		}
	}
}

type rapidDHTB interface {
	Helper()
	Fatalf(string, ...any)
	Fatal(...any)
}

func rapidDHPtr(v int) *int { return &v }

// TestRapidCommittedPersistPrefixAndWatermark covers the committed watermark
// bounds and max-watermark merging.
func TestRapidCommittedPersistPrefixAndWatermark(t *testing.T) {
	hits := rapidDHHits{}
	check := func(tb rapidDHTB, items []proto.Item, commit *int, pageEnd int) ([]proto.Item, int, bool) {
		tb.Helper()
		gotItems, gotThrough, gotFully := committedPersistPrefix(items, commit, pageEnd)
		if commit == nil {
			if len(gotItems) != len(items) || gotThrough != pageEnd || !gotFully {
				tb.Fatalf("nil watermark: items=%d through=%d fully=%v, want %d/%d/true", len(gotItems), gotThrough, gotFully, len(items), pageEnd)
			}
			for i := range items {
				if !reflect.DeepEqual(gotItems[i], items[i]) {
					tb.Fatalf("nil watermark changed item %d", i)
				}
			}
			hits.hit("watermark_nil")
			return gotItems, gotThrough, gotFully
		}
		want := make([]proto.Item, 0, len(items))
		top := 0
		for _, it := range items {
			if it.Seq <= *commit {
				want = append(want, it)
				if it.Seq > top {
					top = it.Seq
				}
			}
		}
		fully := *commit >= pageEnd
		if fully && pageEnd > top {
			top = pageEnd
		}
		if len(gotItems) != len(want) || gotThrough != top || gotFully != fully {
			tb.Fatalf("committedPersistPrefix(items=%d, commit=%d, end=%d) = n=%d through=%d fully=%v, want n=%d through=%d fully=%v",
				len(items), *commit, pageEnd, len(gotItems), gotThrough, gotFully, len(want), top, fully)
		}
		for i := range want {
			if !reflect.DeepEqual(gotItems[i], want[i]) {
				tb.Fatalf("kept item %d = %+v, want %+v", i, gotItems[i], want[i])
			}
		}
		// Kept items are a subsequence of items, all within the watermark.
		for _, it := range gotItems {
			if it.Seq > *commit {
				tb.Fatalf("kept item seq %d above watermark %d", it.Seq, *commit)
			}
		}
		for _, it := range items {
			if it.Seq <= *commit && !slices.ContainsFunc(want, func(o proto.Item) bool { return reflect.DeepEqual(o, it) }) {
				tb.Fatalf("item seq %d at or below watermark %d was dropped", it.Seq, *commit)
			}
		}
		// Through is at least the highest kept sequence (0 when none) and, once
		// fully committed, at least pageEnd.
		maxKept := 0
		for _, it := range gotItems {
			maxKept = max(maxKept, it.Seq)
		}
		if gotThrough < maxKept {
			tb.Fatalf("through %d below highest kept seq %d", gotThrough, maxKept)
		}
		if fully && gotThrough < pageEnd {
			tb.Fatalf("fully committed through %d below pageEnd %d", gotThrough, pageEnd)
		}
		switch {
		case fully:
			hits.hit("watermark_fully_committed")
		case len(gotItems) == 0:
			hits.hit("watermark_none_committed")
		default:
			hits.hit("watermark_partial")
		}
		if fully && *commit > pageEnd {
			hits.hit("watermark_beyond_end")
		}
		if len(items) == 0 {
			hits.hit("items_empty")
		}
		return gotItems, gotThrough, gotFully
	}

	// Deterministic witnesses.
	items := deltaItems(6)
	check(t, items, nil, 6)
	check(t, items, rapidDHPtr(0), 6)
	check(t, items, rapidDHPtr(3), 6)
	check(t, items, rapidDHPtr(6), 6)
	check(t, items, rapidDHPtr(9), 6)
	check(t, nil, rapidDHPtr(4), 4)
	check(t, nil, rapidDHPtr(3), 4)

	// maxCommittedWatermark oracle and pointer independence.
	maxWatermark := func(pages ...Page) *int {
		var best *int
		for _, p := range pages {
			if p.CommittedToSeq == nil {
				continue
			}
			if best == nil || *p.CommittedToSeq > *best {
				v := *p.CommittedToSeq
				best = &v
			}
		}
		return best
	}
	checkWatermark := func(tb rapidDHTB, pages []Page) {
		tb.Helper()
		got := maxCommittedWatermark(pages...)
		want := maxWatermark(pages...)
		if (got == nil) != (want == nil) || (got != nil && *got != *want) {
			tb.Fatalf("maxCommittedWatermark = %v, want %v", got, want)
		}
		if got != nil {
			inputVals := make([]int, len(pages))
			inputSet := make([]bool, len(pages))
			for i, p := range pages {
				if p.CommittedToSeq != nil {
					inputVals[i] = *p.CommittedToSeq
					inputSet[i] = true
					if got == p.CommittedToSeq {
						tb.Fatalf("maxCommittedWatermark returned input page %d's pointer (value %d)", i, inputVals[i])
					}
				}
			}
			*got = -999
			for i, p := range pages {
				if !inputSet[i] {
					continue
				}
				if p.CommittedToSeq == nil || *p.CommittedToSeq != inputVals[i] {
					tb.Fatalf("maxCommittedWatermark aliases input page %d: value now %v, want %d", i, p.CommittedToSeq, inputVals[i])
				}
			}
			hits.hit("watermark_pointer_independent")
		} else {
			hits.hit("watermark_all_nil")
		}
	}
	checkWatermark(t, nil)
	checkWatermark(t, []Page{{}})
	checkWatermark(t, []Page{{CommittedToSeq: rapidDHPtr(2)}, {CommittedToSeq: rapidDHPtr(5)}, {CommittedToSeq: rapidDHPtr(3)}})

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 10).Draw(rt, "nItems")
		items := make([]proto.Item, 0, n)
		seq := 0
		for i := range n {
			seq += rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("seqStep%d", i))
			items = append(items, proto.Item{ID: fmt.Sprintf("i%d", i), Seq: seq, Role: "user", Kind: proto.KindText, Text: "m"})
		}
		pageEnd := rapid.IntRange(0, 12).Draw(rt, "pageEnd")
		var commit *int
		if rapid.Bool().Draw(rt, "hasCommit") {
			commit = rapidDHPtr(rapid.IntRange(0, 14).Draw(rt, "commit"))
		}
		gotItems, gotThrough, gotFully := check(rt, items, commit, pageEnd)
		// Monotonicity in the watermark: a higher watermark keeps a superset and
		// never lowers through or fully.
		if commit != nil {
			higher := rapidDHPtr(*commit + rapid.IntRange(0, 2).Draw(rt, "higher"))
			higherItems, higherThrough, higherFully := committedPersistPrefix(items, higher, pageEnd)
			if len(higherItems) < len(gotItems) {
				rt.Fatalf("higher watermark %d kept fewer items (%d < %d)", *higher, len(higherItems), len(gotItems))
			}
			for _, it := range gotItems {
				if !slices.ContainsFunc(higherItems, func(o proto.Item) bool { return reflect.DeepEqual(o, it) }) {
					rt.Fatalf("higher watermark dropped kept item %+v", it)
				}
			}
			if higherThrough < gotThrough {
				rt.Fatalf("higher watermark lowered through %d -> %d", gotThrough, higherThrough)
			}
			if gotFully && !higherFully {
				rt.Fatal("higher watermark lost full commitment")
			}
		}
		nPages := rapid.IntRange(0, 4).Draw(rt, "nPages")
		pages := make([]Page, 0, nPages)
		for i := range nPages {
			p := Page{}
			if rapid.Bool().Draw(rt, fmt.Sprintf("pageCommit%d", i)) {
				p.CommittedToSeq = rapidDHPtr(rapid.IntRange(-2, 12).Draw(rt, fmt.Sprintf("pageCommitVal%d", i)))
			}
			pages = append(pages, p)
		}
		checkWatermark(rt, pages)
	})
	hits.require(t, "watermark_nil", "watermark_fully_committed", "watermark_none_committed", "watermark_partial",
		"watermark_beyond_end", "items_empty", "watermark_pointer_independent", "watermark_all_nil")
}

// TestRapidQuietCoverageStateAndAliases covers coverage helpers, the quiet
// completion predicate, the quiet done/pending books and alias lookup.
func TestRapidQuietCoverageStateAndAliases(t *testing.T) {
	hits := rapidDHHits{}
	checkCoverage := func(tb rapidDHTB, ranges []logwire.Range) int {
		tb.Helper()
		got := coveredFromStart(&db.ConversationHistory{Coverage: ranges})
		want := -1
		for _, r := range ranges {
			if r.From == 0 {
				want = r.Through
				break
			}
		}
		if got != want {
			tb.Fatalf("coveredFromStart(%+v) = %d, want %d", ranges, got, want)
		}
		if coveredFromStart(nil) != -1 {
			tb.Fatal("coveredFromStart(nil) != -1")
		}
		if want >= 0 {
			hits.hit("covered_from_start_found")
		} else {
			hits.hit("covered_from_start_missing")
		}
		return got
	}
	checkCoverage(t, nil)
	checkCoverage(t, []logwire.Range{{From: 1, Through: 5}})
	checkCoverage(t, []logwire.Range{{From: 0, Through: 3}, {From: 0, Through: 9}})
	checkCoverage(t, []logwire.Range{{From: 2, Through: 4}, {From: 0, Through: 7}})

	checkComplete := func(tb rapidDHTB, h *db.ConversationHistory, rev int64) bool {
		tb.Helper()
		got := quietComplete(h, rev)
		want := h != nil && h.Revision == rev && h.TailSeq != nil && logread.Covers(h.Coverage, 0, *h.TailSeq)
		if got != want {
			tb.Fatalf("quietComplete(%+v, rev=%d) = %v, want %v", h, rev, got, want)
		}
		if got {
			if !logread.Covers(h.Coverage, 0, *h.TailSeq) {
				tb.Fatalf("quietComplete true with no coverage span 0..%d: %+v", *h.TailSeq, h.Coverage)
			}
			hits.hit("quiet_complete_true")
		} else {
			hits.hit("quiet_complete_false")
		}
		return got
	}
	checkComplete(t, nil, 1)
	checkComplete(t, &db.ConversationHistory{Revision: 1, Coverage: []logwire.Range{{From: 0, Through: 5}}}, 1)
	checkComplete(t, &db.ConversationHistory{Revision: 1, TailSeq: rapidDHPtr(5), Coverage: []logwire.Range{{From: 0, Through: 5}}}, 1)
	checkComplete(t, &db.ConversationHistory{Revision: 1, TailSeq: rapidDHPtr(9), Coverage: []logwire.Range{{From: 0, Through: 3}, {From: 0, Through: 9}}}, 1)
	checkComplete(t, &db.ConversationHistory{Revision: 2, TailSeq: rapidDHPtr(5), Coverage: []logwire.Range{{From: 0, Through: 5}}}, 1)
	checkComplete(t, &db.ConversationHistory{Revision: 1, TailSeq: rapidDHPtr(6), Coverage: []logwire.Range{{From: 0, Through: 5}}}, 1)

	// Quiet done book.
	doneC := &Component{}
	doneModel := map[searchKey]int64{}
	checkDone := func(tb rapidDHTB, k searchKey, rev int64, mark bool) {
		tb.Helper()
		if mark {
			doneC.quietMarkDone(k, rev)
			doneModel[k] = rev
			hits.hit("quiet_mark")
		} else {
			got := doneC.quietDone(k, rev)
			want := false
			if v, ok := doneModel[k]; ok && v == rev {
				want = true
			}
			if got != want {
				tb.Fatalf("quietDone(%+v, %d) = %v, want %v", k, rev, got, want)
			}
			if _, ok := doneModel[k]; !ok {
				hits.hit("quiet_done_missing")
			} else if want {
				hits.hit("quiet_done_hit")
			} else {
				hits.hit("quiet_done_other_rev")
			}
		}
	}
	keys := []searchKey{{"pc", "s0"}, {"pc", "s1"}, {"mac", "s0"}}
	checkDone(t, keys[0], 3, false)
	checkDone(t, keys[0], 3, true)
	checkDone(t, keys[0], 3, false)
	checkDone(t, keys[0], 4, false)
	checkDone(t, keys[0], 4, true)
	checkDone(t, keys[0], 4, false)
	checkDone(t, keys[0], 3, false)

	// Quiet pending FIFO and requeue. quietRequeue appends to the pending book
	// initialized by quietScan.
	pendingC := &Component{}
	pendingC.history.quiet.pending = map[string][]proto.Session{}
	pendingModel := map[string][]proto.Session{}
	checkNext := func(tb rapidDHTB, machine string, wantOK bool) {
		tb.Helper()
		got, ok := pendingC.quietNext(machine)
		want := pendingModel[machine]
		if ok != (len(want) > 0) || ok != wantOK {
			tb.Fatalf("quietNext(%q) ok=%v, want %v (model %d rows)", machine, ok, len(want) > 0, len(want))
		}
		if ok {
			if got.SessionID != want[0].SessionID || got.Rev != want[0].Rev {
				tb.Fatalf("quietNext(%q) = %+v, want %+v", machine, got, want[0])
			}
			pendingModel[machine] = want[1:]
			hits.hit("quiet_next_hit")
		} else {
			hits.hit("quiet_next_empty")
		}
	}
	checkRequeue := func(tb rapidDHTB, machine string, row proto.Session) {
		tb.Helper()
		pendingC.quietRequeue(machine, row)
		pendingModel[machine] = append(pendingModel[machine], row)
		hits.hit("quiet_requeue")
	}
	checkNext(t, "pc", false)
	checkRequeue(t, "pc", proto.Session{SessionID: "a", Rev: 1})
	checkRequeue(t, "pc", proto.Session{SessionID: "b", Rev: 2})
	checkRequeue(t, "mac", proto.Session{SessionID: "m", Rev: 3})
	checkNext(t, "pc", true)
	checkRequeue(t, "pc", proto.Session{SessionID: "c", Rev: 4})
	checkNext(t, "pc", true)
	checkNext(t, "mac", true)
	checkNext(t, "mac", false)
	checkNext(t, "pc", true)
	checkNext(t, "pc", false)

	// Quiet lookup across physical aliases.
	aliasesHost := &rapidDHAliasHost{fakeHost: fakeHost{platformtest.NewBase(t)}, aliases: []string{"pc", "pc-old"}}
	aliasC := New(aliasesHost)
	aliasC.history.quiet.found = map[string]map[string]proto.Session{
		"pc-old": {"s-old": {SessionID: "s-old", Rev: 7}},
		"other":  {"s-other": {SessionID: "s-other", Rev: 8}},
	}
	if got, ok := aliasC.Quiet("pc", "s-old"); !ok || got.Rev != 7 {
		t.Fatalf("Quiet across alias = %+v, %v", got, ok)
	}
	if _, ok := aliasC.Quiet("pc", "s-other"); ok {
		t.Fatal("Quiet matched a non-alias machine")
	}
	hits.hit("quiet_alias_lookup")

	rapid.Check(t, func(rt *rapid.T) {
		// Coverage and quietComplete.
		nRanges := rapid.IntRange(0, 4).Draw(rt, "nRanges")
		ranges := make([]logwire.Range, 0, nRanges)
		for i := range nRanges {
			ranges = append(ranges, logwire.Range{
				From:    rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("from%d", i)),
				Through: rapid.IntRange(0, 8).Draw(rt, fmt.Sprintf("through%d", i)),
			})
		}
		checkCoverage(rt, ranges)
		var tail *int
		if rapid.Bool().Draw(rt, "hasTail") {
			tail = rapidDHPtr(rapid.IntRange(0, 8).Draw(rt, "tail"))
		}
		rev := int64(rapid.IntRange(0, 3).Draw(rt, "rev"))
		h := &db.ConversationHistory{Revision: rev, TailSeq: tail, Coverage: ranges}
		if rapid.Bool().Draw(rt, "nilHistory") {
			h = nil
		}
		checkComplete(rt, h, int64(rapid.IntRange(0, 3).Draw(rt, "queryRev")))

		// Quiet book interleaving (pending initialized as quietScan does).
		c := &Component{}
		c.history.quiet.pending = map[string][]proto.Session{}
		modelDone := map[searchKey]int64{}
		modelPending := map[string][]proto.Session{}
		nOps := rapid.IntRange(1, 12).Draw(rt, "nOps")
		for i := range nOps {
			op := rapid.IntRange(0, 3).Draw(rt, fmt.Sprintf("op%d", i))
			k := keys[rapid.IntRange(0, len(keys)-1).Draw(rt, fmt.Sprintf("key%d", i))]
			rev := int64(rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("rev%d", i)))
			machine := []string{"pc", "mac"}[rapid.IntRange(0, 1).Draw(rt, fmt.Sprintf("machine%d", i))]
			switch op {
			case 0:
				c.quietMarkDone(k, rev)
				modelDone[k] = rev
				hits.hit("quiet_mark")
			case 1:
				got := c.quietDone(k, rev)
				want := false
				if v, ok := modelDone[k]; ok && v == rev {
					want = true
				}
				if got != want {
					rt.Fatalf("quietDone(%+v,%d) = %v, want %v", k, rev, got, want)
				}
			case 2:
				row := proto.Session{SessionID: fmt.Sprintf("s%d", i), Rev: rev}
				c.quietRequeue(machine, row)
				modelPending[machine] = append(modelPending[machine], row)
				hits.hit("quiet_requeue")
			case 3:
				got, ok := c.quietNext(machine)
				want := modelPending[machine]
				if ok != (len(want) > 0) {
					rt.Fatalf("quietNext(%q) ok=%v, want %v", machine, ok, len(want) > 0)
				}
				if ok {
					if got.SessionID != want[0].SessionID || got.Rev != want[0].Rev {
						rt.Fatalf("quietNext(%q) = %+v, want %+v", machine, got, want[0])
					}
					modelPending[machine] = want[1:]
					hits.hit("quiet_next_hit")
				} else {
					hits.hit("quiet_next_empty")
				}
			}
			// Pending book matches the model at every step.
			c.history.mu.Lock()
			for _, m := range []string{"pc", "mac"} {
				got := c.history.quiet.pending[m]
				if len(got) != len(modelPending[m]) {
					c.history.mu.Unlock()
					rt.Fatalf("pending[%q] len = %d, want %d", m, len(got), len(modelPending[m]))
				}
				for j := range got {
					if got[j].SessionID != modelPending[m][j].SessionID || got[j].Rev != modelPending[m][j].Rev {
						c.history.mu.Unlock()
						rt.Fatalf("pending[%q][%d] = %+v, want %+v", m, j, got[j], modelPending[m][j])
					}
				}
			}
			c.history.mu.Unlock()
		}
	})
	hits.require(t, "covered_from_start_found", "covered_from_start_missing", "quiet_complete_true", "quiet_complete_false",
		"quiet_mark", "quiet_done_missing", "quiet_done_hit", "quiet_done_other_rev", "quiet_next_hit", "quiet_next_empty",
		"quiet_requeue", "quiet_alias_lookup")
}

type rapidDHAliasHost struct {
	fakeHost
	aliases []string
}

func (h *rapidDHAliasHost) PhysicalAliases(string) []string { return h.aliases }

// rapidDHQuietHost judges a quiet row by its assistant mark or its directory,
// as production's historyEligible does, and never accepts a pane row.
type rapidDHQuietHost struct {
	fakeHost
	c *Component
}

func (h *rapidDHQuietHost) Eligible(_ context.Context, machine, sid string) bool {
	row, ok := h.c.Quiet(machine, sid)
	return ok && row.PaneID == "" && (row.Assistant || identity.IsAssistantDir(row.Cwd))
}

func rapidDHQuietFixture(t *testing.T) (*Component, *rapidDHQuietHost, *quietNode, *pageStore) {
	t.Helper()
	base := platformtest.NewBase(t)
	st := newPageStore()
	base.SetStore(st)
	base.SetDevices(assistantwire.Device{ID: "pc", Online: true})
	node := &quietNode{pages: map[string]int{}, transcripts: map[string]bool{}}
	base.HandleCalls(node.answer)
	h := &rapidDHQuietHost{fakeHost: fakeHost{base}}
	h.c = New(h)
	return h.c, h, node, st
}

// TestRapidQuietScanFilteringAndSweepBudget covers quietScan's filtering and
// pending order plus sweepQuiet's budget bounds and eventual completeness.
func TestRapidQuietScanFilteringAndSweepBudget(t *testing.T) {
	ctx := context.Background()
	hits := rapidDHHits{}
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	home := "/home/example"
	assistantDir := identity.AssistantDir(home)
	healthDir := identity.HealthDir(home)

	// Independent oracle for IsAssistantSubagent on the generated row fields.
	subagentOracle := func(row proto.Session) bool {
		return row.IsSubagent || row.ParentSessionID != "" || row.AskingParentSessionID() != "" ||
			(row.RootSessionID != "" && row.RootSessionID != row.SessionID) ||
			(row.AgentIntroduced() && !row.StartedByPersona)
	}
	// Build a deterministic catalog covering every filter branch.
	catalog := []proto.Session{
		{SessionID: "", Assistant: true, Rev: 1, UpdatedAt: now},
		{SessionID: "listed", Assistant: true, Rev: 1, UpdatedAt: now},
		{SessionID: "pane", Assistant: true, PaneID: "%1", Rev: 1, UpdatedAt: now},
		{SessionID: "deleted", Assistant: true, Rev: 1, UpdatedAt: now},
		{SessionID: "subagent", Assistant: true, IsSubagent: true, Rev: 1, UpdatedAt: now},
		{SessionID: "health-space", Assistant: true, Space: identity.SpaceHealth, Rev: 1, UpdatedAt: now},
		{SessionID: "health-cwd", Assistant: true, Cwd: healthDir, Rev: 1, UpdatedAt: now},
		{SessionID: "coding", Rev: 1, Cwd: "/code/repo", UpdatedAt: now},
		{SessionID: "assistant", Assistant: true, Rev: 1, UpdatedAt: now},
		{SessionID: "assistant-dir", Rev: 1, Cwd: assistantDir, UpdatedAt: now},
		{SessionID: "assistant", Assistant: true, Rev: 2, UpdatedAt: now.Add(-time.Hour)},
		{SessionID: "tie-b", Assistant: true, Rev: 3, UpdatedAt: now.Add(time.Minute)},
		{SessionID: "tie-a", Assistant: true, Rev: 4, UpdatedAt: now.Add(time.Minute)},
	}
	catalog[3].SetDeleted(true)
	catalog[8].SetSubagentOrigin("")

	oracleScan := func(rows []proto.Session, listed map[string]bool) (map[string]proto.Session, []proto.Session) {
		found := map[string]proto.Session{}
		var pending []proto.Session
		for _, row := range rows {
			c := row
			if c.SessionID == "" || listed[c.SessionID] || c.PaneID != "" || c.IsDeleted() || subagentOracle(c) ||
				c.Space == identity.SpaceHealth || identity.InHealthSpace(c.Cwd) {
				continue
			}
			if !c.Assistant && !identity.IsAssistantDir(c.Cwd) {
				continue
			}
			c.MachineID, c.Title, c.LastText = "pc", "", ""
			found[c.SessionID] = c
			pending = append(pending, c)
		}
		slices.SortStableFunc(pending, func(a, b proto.Session) int { return a.UpdatedAt.Compare(b.UpdatedAt) })
		return found, pending
	}

	compareFound := func(tb rapidDHTB, c *Component, wantFound map[string]proto.Session, wantPending []proto.Session) {
		tb.Helper()
		c.history.mu.Lock()
		gotFound := c.history.quiet.found["pc"]
		gotPending := slices.Clone(c.history.quiet.pending["pc"])
		c.history.mu.Unlock()
		if len(gotFound) != len(wantFound) {
			tb.Fatalf("found = %d, want %d (%v vs %v)", len(gotFound), len(wantFound), gotFound, wantFound)
		}
		for id, want := range wantFound {
			got, ok := gotFound[id]
			if !ok || got.Rev != want.Rev || got.Assistant != want.Assistant || got.MachineID != "pc" || got.Title != "" || got.LastText != "" || !got.UpdatedAt.Equal(want.UpdatedAt) {
				tb.Fatalf("found[%q] = %+v, want %+v", id, got, want)
			}
		}
		if len(gotPending) != len(wantPending) {
			tb.Fatalf("pending = %d rows, want %d (%v vs %v)", len(gotPending), len(wantPending), gotPending, wantPending)
		}
		for i := range wantPending {
			if gotPending[i].SessionID != wantPending[i].SessionID || gotPending[i].Rev != wantPending[i].Rev {
				tb.Fatalf("pending[%d] = %+v, want %+v", i, gotPending[i], wantPending[i])
			}
		}
	}

	// Deterministic witness: scan catalog and check filter + stable sort + scan cadence.
	{
		c, _, node, _ := rapidDHQuietFixture(t)
		UseClock(c, func() time.Time { return now })
		node.scan = catalog
		listed := map[string]bool{"listed": true}
		wantFound, wantPending := oracleScan(catalog, listed)
		c.quietScan(ctx, "pc", listed)
		if node.scans != 1 {
			t.Fatalf("first quietScan scans = %d, want 1", node.scans)
		}
		compareFound(t, c, wantFound, wantPending)
		for _, row := range catalog {
			switch {
			case row.SessionID == "":
				hits.hit("filter_empty_id")
			case listed[row.SessionID]:
				hits.hit("filter_listed")
			case row.PaneID != "":
				hits.hit("filter_pane")
			case row.IsDeleted():
				hits.hit("filter_deleted")
			case subagentOracle(row):
				hits.hit("filter_subagent")
			case row.Space == identity.SpaceHealth:
				hits.hit("filter_health_space")
			case identity.InHealthSpace(row.Cwd):
				hits.hit("filter_health_cwd")
			case !row.Assistant && !identity.IsAssistantDir(row.Cwd):
				hits.hit("filter_coding")
			case row.Assistant:
				hits.hit("filter_assistant")
			default:
				hits.hit("filter_assistant_dir")
			}
		}
		hits.hit("scan_first_due")
		// Pending non-empty: not due even after the scan interval.
		UseClock(c, func() time.Time { return now.Add(quietScanEvery + time.Minute) })
		c.quietScan(ctx, "pc", listed)
		if node.scans != 1 {
			t.Fatalf("scan ran while pending rows wait: %d", node.scans)
		}
		hits.hit("scan_pending_not_due")
		// Drain pending; before the interval not due, at the interval due.
		for {
			if _, ok := c.quietNext("pc"); !ok {
				break
			}
		}
		UseClock(c, func() time.Time { return now.Add(time.Minute) })
		c.quietScan(ctx, "pc", listed)
		if node.scans != 1 {
			t.Fatalf("scan ran before the interval: %d", node.scans)
		}
		hits.hit("scan_before_interval_not_due")
		UseClock(c, func() time.Time { return now.Add(quietScanEvery + time.Minute) })
		c.quietScan(ctx, "pc", listed)
		if node.scans != 2 {
			t.Fatalf("scan did not rerun after the interval: %d", node.scans)
		}
		hits.hit("scan_due_again")
	}

	// Deterministic witness: zero-read budget scans but stores nothing and keeps pending.
	{
		c, _, node, st := rapidDHQuietFixture(t)
		UseClock(c, func() time.Time { return now })
		node.scan = catalog
		c.sweepQuiet(ctx, st, "pc", "pc", nil, &quietBudget{reads: 0, checks: 32})
		if node.scans != 1 || len(st.stored("pc", "assistant", "assistant-dir")) != 0 {
			t.Fatalf("zero-read sweep: scans=%d stored=%v", node.scans, st.stored("pc", "assistant", "assistant-dir"))
		}
		hits.hit("sweep_zero_reads")
	}

	// Randomized scan filtering and sweep budget.
	ids := []string{"", "s0", "s1", "s2", "listed"}
	spaceChoices := []string{"", identity.SpaceHealth}
	cwdChoices := []string{"", assistantDir, healthDir, "/code/repo"}
	rapid.Check(t, func(rt *rapid.T) {
		nRows := rapid.IntRange(0, 7).Draw(rt, "nRows")
		rows := make([]proto.Session, 0, nRows)
		for i := range nRows {
			row := proto.Session{
				SessionID:        ids[rapid.IntRange(0, len(ids)-1).Draw(rt, fmt.Sprintf("id%d", i))],
				Assistant:        rapid.Bool().Draw(rt, fmt.Sprintf("assistant%d", i)),
				Rev:              int64(rapid.IntRange(1, 5).Draw(rt, fmt.Sprintf("rev%d", i))),
				UpdatedAt:        now.Add(time.Duration(rapid.IntRange(-3, 3).Draw(rt, fmt.Sprintf("updated%d", i))) * time.Minute),
				Space:            spaceChoices[rapid.IntRange(0, 1).Draw(rt, fmt.Sprintf("space%d", i))],
				Cwd:              cwdChoices[rapid.IntRange(0, len(cwdChoices)-1).Draw(rt, fmt.Sprintf("cwd%d", i))],
				IsSubagent:       rapid.Bool().Draw(rt, fmt.Sprintf("subagent%d", i)),
				StartedByPersona: rapid.Bool().Draw(rt, fmt.Sprintf("started%d", i)),
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("pane%d", i)) {
				row.PaneID = "%1"
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("deleted%d", i)) {
				row.SetDeleted(true)
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("parent%d", i)) {
				row.ParentSessionID = "parent"
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("root%d", i)) {
				row.RootSessionID = "root"
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("asking%d", i)) {
				row.SetAskingParentSessionID("asker")
			}
			if rapid.Bool().Draw(rt, fmt.Sprintf("introduced%d", i)) {
				row.SetAgentIntroduced(true)
			}
			rows = append(rows, row)
		}
		listed := map[string]bool{}
		if rapid.Bool().Draw(rt, "listedFlag") {
			listed["listed"] = true
		}
		wantFound, wantPending := oracleScan(rows, listed)

		c, _, node, _ := rapidDHQuietFixture(t)
		UseClock(c, func() time.Time { return now })
		node.scan = rows
		c.quietScan(ctx, "pc", listed)
		if node.scans != 1 {
			rt.Fatalf("quietScan scans = %d, want 1", node.scans)
		}
		compareFound(rt, c, wantFound, wantPending)
		for id := range wantFound {
			if row, ok := c.Quiet("pc", id); !ok || row.Rev != wantFound[id].Rev {
				rt.Fatalf("Quiet(%q) = %+v, %v; want %+v", id, row, ok, wantFound[id])
			}
		}
		// Count filter branches reached by the generated rows.
		for _, row := range rows {
			switch {
			case row.SessionID == "":
				hits.hit("filter_empty_id")
			case listed[row.SessionID]:
				hits.hit("filter_listed")
			case row.PaneID != "":
				hits.hit("filter_pane")
			case row.IsDeleted():
				hits.hit("filter_deleted")
			case subagentOracle(row):
				hits.hit("filter_subagent")
			case row.Space == identity.SpaceHealth:
				hits.hit("filter_health_space")
			case identity.InHealthSpace(row.Cwd):
				hits.hit("filter_health_cwd")
			case !row.Assistant && !identity.IsAssistantDir(row.Cwd):
				hits.hit("filter_coding")
			case row.Assistant:
				hits.hit("filter_assistant")
			default:
				hits.hit("filter_assistant_dir")
			}
		}
		// Single sweep with a random budget.
		reads := rapid.IntRange(0, 3).Draw(rt, "budgetReads")
		checks := rapid.IntRange(0, 5).Draw(rt, "budgetChecks")
		c2, _, node2, st2 := rapidDHQuietFixture(t)
		UseClock(c2, func() time.Time { return now })
		node2.scan = rows
		storedIDs := []string{"s0", "s1", "s2", "listed"}
		beforeStored := len(st2.stored("pc", storedIDs...))
		pagesBefore := totalNodePages(node2)
		c2.sweepQuiet(ctx, st2, "pc", "pc", nil, &quietBudget{reads: reads, checks: checks})
		storedNow := len(st2.stored("pc", storedIDs...))
		storedAdded := storedNow - beforeStored
		pagesDelta := totalNodePages(node2) - pagesBefore
		if storedAdded > reads || storedAdded > checks {
			rt.Fatalf("single sweep stored %d rows with budget reads=%d checks=%d", storedAdded, reads, checks)
		}
		if pagesDelta > reads*8 {
			rt.Fatalf("single sweep made %d source page calls with budget reads=%d (max 8 per conversation)", pagesDelta, reads)
		}
		if reads == 0 && storedAdded != 0 {
			rt.Fatalf("zero-read budget stored %d rows", storedAdded)
		}
		if checks == 0 && storedAdded != 0 {
			rt.Fatalf("zero-check budget stored %d rows", storedAdded)
		}
		// Repeated sweeps with a full budget eventually drain every pending quiet
		// row and store every found conversation. Rows may share a session id with
		// different revisions; pending is timestamp-sorted, so an id's final done
		// marker is its last pending row, not the last input row in found.
		wantDone := map[string]int64{}
		for _, row := range wantPending {
			wantDone[row.SessionID] = row.Rev
		}
		pendingLeft := func() int {
			c2.history.mu.Lock()
			defer c2.history.mu.Unlock()
			return len(c2.history.quiet.pending["pc"])
		}
		for sweep := 0; sweep < len(wantPending)+2; sweep++ {
			UseClock(c2, func() time.Time { return now })
			c2.sweepQuiet(ctx, st2, "pc", "pc", nil, &quietBudget{reads: quietReadsPerSweep, checks: quietChecksPerSweep})
			if pendingLeft() == 0 {
				break
			}
		}
		if left := pendingLeft(); left != 0 {
			rt.Fatalf("repeated sweeps left %d pending quiet rows", left)
		}
		ids := make([]string, 0, len(wantFound))
		for id := range wantFound {
			ids = append(ids, id)
		}
		if stored := len(st2.stored("pc", ids...)); stored != len(wantFound) {
			rt.Fatalf("eventually stored %d of %d found conversations", stored, len(wantFound))
		}
		for id, rev := range wantDone {
			if !c2.quietDone(searchKey{"pc", id}, rev) {
				rt.Fatalf("conversation %q not marked done at rev %d", id, rev)
			}
		}
		hits.hit("sweep_eventually_complete")
	})
	hits.require(t, "scan_first_due", "scan_pending_not_due", "scan_before_interval_not_due", "scan_due_again",
		"sweep_zero_reads", "filter_empty_id", "filter_listed", "filter_pane", "filter_deleted", "filter_subagent",
		"filter_health_space", "filter_health_cwd", "filter_coding", "filter_assistant", "filter_assistant_dir",
		"sweep_eventually_complete")
}

// TestRapidQuietSweepDuplicateSessionRevisionsBoundary regresses the quiet
// sweep boundary where one scan reports five eligible rows with the same
// session id, distinct revisions and increasing timestamps. The 4-read sweep
// budget stores the four oldest revisions first; the fifth stays pending and
// its revision becomes the final done marker on the next sweep.
func TestRapidQuietSweepDuplicateSessionRevisionsBoundary(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	rows := make([]proto.Session, 0, 5)
	for i := range 5 {
		rows = append(rows, proto.Session{
			SessionID: "s0",
			Assistant: true,
			Rev:       int64(i + 1),
			UpdatedAt: now.Add(time.Duration(i) * time.Minute),
		})
	}
	c, _, node, st := rapidDHQuietFixture(t)
	UseClock(c, func() time.Time { return now })
	node.scan = rows
	c.quietScan(ctx, "pc", nil)
	if got, ok := c.Quiet("pc", "s0"); !ok || got.Rev != 5 {
		t.Fatalf("Quiet(s0) = %+v, %v; want rev 5 from the last input row", got, ok)
	}
	budget := func() *quietBudget {
		return &quietBudget{reads: quietReadsPerSweep, checks: quietChecksPerSweep}
	}
	c.sweepQuiet(ctx, st, "pc", "pc", nil, budget())
	history, err := st.ConversationHistory(ctx, "pc", "s0")
	if err != nil || history == nil || history.Revision != 4 {
		t.Fatalf("after first 4-read sweep history = %+v, err = %v; want revision 4", history, err)
	}
	if !c.quietDone(searchKey{"pc", "s0"}, 4) || c.quietDone(searchKey{"pc", "s0"}, 5) {
		t.Fatalf("after first sweep done(4)=%v done(5)=%v; want true/false",
			c.quietDone(searchKey{"pc", "s0"}, 4), c.quietDone(searchKey{"pc", "s0"}, 5))
	}
	c.history.mu.Lock()
	remaining := slices.Clone(c.history.quiet.pending["pc"])
	c.history.mu.Unlock()
	if len(remaining) != 1 || remaining[0].SessionID != "s0" || remaining[0].Rev != 5 {
		t.Fatalf("after first sweep pending = %+v; want only rev 5 for s0", remaining)
	}
	c.sweepQuiet(ctx, st, "pc", "pc", nil, budget())
	history, err = st.ConversationHistory(ctx, "pc", "s0")
	if err != nil || history == nil || history.Revision != 5 {
		t.Fatalf("after second sweep history = %+v, err = %v; want revision 5", history, err)
	}
	if !c.quietDone(searchKey{"pc", "s0"}, 5) {
		t.Fatal("after second sweep conversation s0 not done at rev 5")
	}
}

func totalNodePages(n *quietNode) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	total := 0
	for _, v := range n.pages {
		total += v
	}
	return total
}

// TestRapidDeltaHelpersAndPageEncoding covers newestHistoryRead, flight keys,
// noteDeltaSynced, deltaItemNeedsUpgrade, pageTaker/answerPage and Page.endSeq.
func TestRapidDeltaHelpersAndPageEncoding(t *testing.T) {
	ctx := context.Background()
	hits := rapidDHHits{}

	// newestHistoryRead oracle.
	checkNewest := func(tb rapidDHTB, p Params) {
		tb.Helper()
		got := newestHistoryRead(p)
		want := p.Before == nil && p.After == nil && p.Through == nil && !p.Strict
		if got != want {
			tb.Fatalf("newestHistoryRead(%+v) = %v, want %v", p, got, want)
		}
		if got {
			hits.hit("newest_true")
		} else {
			hits.hit("newest_false")
		}
	}
	checkNewest(t, Params{})
	checkNewest(t, Params{Before: rapidDHPtr(1)})
	checkNewest(t, Params{After: rapidDHPtr(1)})
	checkNewest(t, Params{Through: rapidDHPtr(1)})
	checkNewest(t, Params{Strict: true})

	// deltaFlightKey injectivity and logical flags.
	type flightTuple struct {
		machine, sid, history string
		tail                  int
		logicalSource         bool
		logicalOnly           bool
	}
	ctxFor := func(logicalSource, logicalOnly bool) context.Context {
		c := ctx
		if logicalSource {
			c = context.WithValue(c, histguard.LogicalSourceKey{}, true)
		}
		if logicalOnly {
			c = context.WithValue(c, histguard.LogicalHistoryOnlyKey{}, true)
		}
		return c
	}
	keyOf := func(t flightTuple) string {
		return deltaFlightKey(ctxFor(t.logicalSource, t.logicalOnly), t.machine, t.sid, t.history, t.tail)
	}
	seenKeys := map[string]flightTuple{}
	tuples := []flightTuple{
		{"pc", "s1", "h1", 1, false, false},
		{"pc", "s1", "h1", 1, true, false},
		{"pc", "s1", "h1", 1, false, true},
		{"pc", "s1", "h1", 1, true, true},
		{"pc", "s1", "h1", 2, false, false},
		{"pc", "s1", "h2", 1, false, false},
		{"pc", "s2", "h1", 1, false, false},
		{"mac", "s1", "h1", 1, false, false},
	}
	for _, tpl := range tuples {
		k := keyOf(tpl)
		if prev, dup := seenKeys[k]; dup && prev != tpl {
			t.Fatalf("deltaFlightKey collision for %+v and %+v", prev, tpl)
		}
		seenKeys[k] = tpl
		if k != keyOf(tpl) {
			t.Fatalf("deltaFlightKey not deterministic for %+v", tpl)
		}
	}
	hits.hit("flight_key_distinct")

	// noteDeltaSynced stateful model.
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	c := &Component{}
	UseClock(c, func() time.Time { return now })
	keys := []searchKey{{"pc", "s0"}, {"pc", "s1"}, {"mac", "s0"}}
	var checked map[searchKey]uint64
	var probed map[searchKey]time.Time
	var retry map[searchKey]historyRetry
	syncOp := func(tb rapidDHTB, k searchKey, change uint64, revision int64) {
		tb.Helper()
		beforeChecked := uint64(0)
		if checked != nil {
			beforeChecked = checked[k]
		}
		hadRetry := false
		var beforeRetry historyRetry
		if retry != nil {
			beforeRetry, hadRetry = retry[k]
		}
		c.noteDeltaSynced(k, change, revision)
		if checked == nil {
			checked = map[searchKey]uint64{}
		}
		if change > checked[k] {
			checked[k] = change
		}
		if probed == nil {
			probed = map[searchKey]time.Time{}
		}
		probed[k] = now
		if hadRetry && beforeRetry.revision <= revision && beforeRetry.change <= change {
			delete(retry, k)
		}
		if change > beforeChecked {
			hits.hit("delta_checked_raised")
		} else {
			hits.hit("delta_checked_kept")
		}
		if hadRetry {
			if _, still := retry[k]; still {
				if beforeRetry.revision > revision {
					hits.hit("delta_retry_kept_revision")
				} else {
					hits.hit("delta_retry_kept_change")
				}
			} else {
				hits.hit("delta_retry_deleted")
			}
		} else {
			hits.hit("delta_retry_absent")
		}
		c.history.mu.Lock()
		if !reflect.DeepEqual(c.history.checked, checked) || !reflect.DeepEqual(c.history.probed, probed) || !reflect.DeepEqual(c.history.retry, retry) {
			c.history.mu.Unlock()
			tb.Fatalf("noteDeltaSynced state = checked %v probed %v retry %v, want %v %v %v",
				c.history.checked, c.history.probed, c.history.retry, checked, probed, retry)
		}
		// checked is monotonic per key.
		if c.history.checked[k] < beforeChecked {
			c.history.mu.Unlock()
			tb.Fatalf("checked[%+v] decreased %d -> %d", k, beforeChecked, c.history.checked[k])
		}
		c.history.mu.Unlock()
	}
	// Deterministic witnesses.
	syncOp(t, keys[0], 2, 1)
	syncOp(t, keys[0], 1, 5)
	retry = map[searchKey]historyRetry{keys[0]: {revision: 3, change: 2}, keys[1]: {revision: 9, change: 0}, keys[2]: {revision: 0, change: 9}}
	c.history.mu.Lock()
	c.history.retry = map[searchKey]historyRetry{keys[0]: {revision: 3, change: 2}, keys[1]: {revision: 9, change: 0}, keys[2]: {revision: 0, change: 9}}
	c.history.mu.Unlock()
	syncOp(t, keys[0], 2, 3) // deletes
	syncOp(t, keys[1], 1, 1) // kept: revision too high
	syncOp(t, keys[2], 1, 1) // kept: change too high

	// deltaItemNeedsUpgrade catalog + FullSize bounds.
	notice := "The tool's output was truncated (1234 bytes). You can find the full output in a file at /home/u/.persona/antigravity/steps/12/output.txt."
	notices := []struct {
		text  string
		match bool
	}{
		{notice, true},
		{"The tool's output was truncated (12 bytes).", false},
		{"The tool's output was truncated (12 bytes). You can find the full output at /x/output.txt.", false},
		{"truncated at /a/steps/1/output.txt", false},
	}
	checkUpgrade := func(tb rapidDHTB, it proto.Item) {
		tb.Helper()
		got := deltaItemNeedsUpgrade(it)
		want := (it.FullSize > 0 && it.FullSize <= logwire.MaxItemBytes) ||
			(it.FullSize == 0 && it.Kind == proto.KindToolResult && rapidDHNoticeMatches(notices, it.Text))
		if got != want {
			tb.Fatalf("deltaItemNeedsUpgrade(%+v) = %v, want %v", it, got, want)
		}
		switch {
		case it.FullSize > 0 && it.FullSize <= logwire.MaxItemBytes:
			hits.hit("upgrade_sized")
		case it.FullSize > logwire.MaxItemBytes:
			hits.hit("upgrade_too_large")
		case it.FullSize < 0:
			hits.hit("upgrade_negative")
		case it.FullSize == 0 && want:
			hits.hit("upgrade_notice")
		default:
			hits.hit("upgrade_none")
		}
	}
	for _, n := range notices {
		checkUpgrade(t, proto.Item{Kind: proto.KindToolResult, Text: n.text})
		checkUpgrade(t, proto.Item{Kind: proto.KindText, Text: n.text})
	}
	checkUpgrade(t, proto.Item{Kind: proto.KindText, FullSize: 1})
	checkUpgrade(t, proto.Item{Kind: proto.KindText, FullSize: logwire.MaxItemBytes})
	checkUpgrade(t, proto.Item{Kind: proto.KindText, FullSize: logwire.MaxItemBytes + 1})
	checkUpgrade(t, proto.Item{Kind: proto.KindText, FullSize: -1})

	// Page.endSeq oracle.
	checkEnd := func(tb rapidDHTB, p Page) {
		tb.Helper()
		got := p.endSeq()
		want := intValue(p.ToSeq)
		for _, it := range p.Items {
			want = max(want, it.Seq)
		}
		if got != want {
			tb.Fatalf("endSeq(%+v) = %d, want %d", p, got, want)
		}
		if p.ToSeq == nil {
			hits.hit("end_seq_nil_to")
		}
	}
	checkEnd(t, Page{})
	checkEnd(t, Page{ToSeq: rapidDHPtr(5)})
	checkEnd(t, Page{ToSeq: rapidDHPtr(2), Items: []proto.Item{{Seq: 7}}})

	// pageTaker and answerPage.
	page := Page{Items: deltaItems(3), History: "h1", ToSeq: rapidDHPtr(3)}
	noTaker, sameCtx := pageTaker(ctx)
	if noTaker != nil || sameCtx != ctx {
		t.Fatal("pageTaker without a taker did not return nil and the same context")
	}
	hits.hit("taker_absent")
	taken := 0
	var took Page
	withTake := WithPageTaker(ctx, func(p Page) { taken++; took = p })
	take, stripped := pageTaker(withTake)
	if take == nil || taken != 0 {
		t.Fatal("pageTaker did not return the taker before it ran")
	}
	if inner, _ := pageTaker(stripped); inner != nil {
		t.Fatal("stripped context still carries the taker")
	}
	raw, err := answerPage(take, page)
	if err != nil || string(raw) != "null" || taken != 1 || len(took.Items) != 3 {
		t.Fatalf("answerPage with taker: raw=%s err=%v taken=%d", raw, err, taken)
	}
	hits.hit("answer_taken")
	raw, err = answerPage(nil, page)
	wantRaw, _ := json.Marshal(page)
	if err != nil || string(raw) != string(wantRaw) {
		t.Fatalf("answerPage without taker = %s, %v; want %s", raw, err, wantRaw)
	}
	hits.hit("answer_encoded")
	if string(takenPage) != "null" {
		t.Fatalf("takenPage = %s, want null", takenPage)
	}
	if tk, _ := pageTaker(WithPageTaker(ctx, nil)); tk != nil {
		t.Fatal("nil taker was installed")
	}
	hits.hit("taker_nil")
	nested := WithPageTaker(WithPageTaker(ctx, func(Page) {}), func(p Page) { took = p })
	if tk, _ := pageTaker(nested); tk == nil {
		t.Fatal("nested taker missing")
	}

	rapid.Check(t, func(rt *rapid.T) {
		// newestHistoryRead.
		var p Params
		if rapid.Bool().Draw(rt, "before") {
			p.Before = rapidDHPtr(1)
		}
		if rapid.Bool().Draw(rt, "after") {
			p.After = rapidDHPtr(1)
		}
		if rapid.Bool().Draw(rt, "through") {
			p.Through = rapidDHPtr(1)
		}
		p.Strict = rapid.Bool().Draw(rt, "strict")
		checkNewest(rt, p)

		// Flight key.
		tpl := flightTuple{
			machine:       []string{"pc", "mac"}[rapid.IntRange(0, 1).Draw(rt, "machine")],
			sid:           []string{"s0", "s1"}[rapid.IntRange(0, 1).Draw(rt, "sid")],
			history:       []string{"h0", "h1"}[rapid.IntRange(0, 1).Draw(rt, "history")],
			tail:          rapid.IntRange(0, 3).Draw(rt, "tail"),
			logicalSource: rapid.Bool().Draw(rt, "logicalSource"),
			logicalOnly:   rapid.Bool().Draw(rt, "logicalOnly"),
		}
		if keyOf(tpl) != keyOf(tpl) {
			rt.Fatal("deltaFlightKey not deterministic")
		}
		for _, other := range tuples {
			if other != tpl && keyOf(other) == keyOf(tpl) {
				rt.Fatalf("deltaFlightKey collision %+v vs %+v", other, tpl)
			}
		}

		// noteDeltaSynced randomized interleaving.
		c := &Component{}
		UseClock(c, func() time.Time { return now })
		var modelChecked map[searchKey]uint64
		var modelProbed map[searchKey]time.Time
		var modelRetry map[searchKey]historyRetry
		for _, k := range keys {
			if rapid.Bool().Draw(rt, fmt.Sprintf("hasRetry%s%s", k.machine, k.session)) {
				if modelRetry == nil {
					modelRetry = map[searchKey]historyRetry{}
				}
				modelRetry[k] = historyRetry{
					revision: int64(rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("retryRev%s%s", k.machine, k.session))),
					change:   uint64(rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("retryChange%s%s", k.machine, k.session))),
				}
			}
		}
		if len(modelRetry) > 0 {
			c.history.mu.Lock()
			c.history.retry = map[searchKey]historyRetry{}
			for k, v := range modelRetry {
				c.history.retry[k] = v
			}
			c.history.mu.Unlock()
		}
		nOps := rapid.IntRange(1, 8).Draw(rt, "nSyncOps")
		for i := range nOps {
			k := keys[rapid.IntRange(0, len(keys)-1).Draw(rt, fmt.Sprintf("syncKey%d", i))]
			change := uint64(rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("syncChange%d", i)))
			revision := int64(rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("syncRev%d", i)))
			beforeChecked := uint64(0)
			if modelChecked != nil {
				beforeChecked = modelChecked[k]
			}
			hadRetry, beforeRetry := false, historyRetry{}
			if r, ok := modelRetry[k]; ok {
				hadRetry, beforeRetry = true, r
			}
			c.noteDeltaSynced(k, change, revision)
			if modelChecked == nil {
				modelChecked = map[searchKey]uint64{}
			}
			if change > modelChecked[k] {
				modelChecked[k] = change
			}
			if modelProbed == nil {
				modelProbed = map[searchKey]time.Time{}
			}
			modelProbed[k] = now
			if hadRetry && beforeRetry.revision <= revision && beforeRetry.change <= change {
				delete(modelRetry, k)
			}
			c.history.mu.Lock()
			if !reflect.DeepEqual(c.history.checked, modelChecked) || !reflect.DeepEqual(c.history.probed, modelProbed) ||
				!reflect.DeepEqual(c.history.retry, modelRetry) {
				c.history.mu.Unlock()
				rt.Fatalf("noteDeltaSynced mismatch after op %d: checked=%v probed=%v retry=%v; want %v %v %v",
					i, c.history.checked, c.history.probed, c.history.retry, modelChecked, modelProbed, modelRetry)
			}
			if c.history.checked[k] < beforeChecked {
				c.history.mu.Unlock()
				rt.Fatal("checked decreased")
			}
			c.history.mu.Unlock()
			if change > beforeChecked {
				hits.hit("delta_checked_raised")
			} else {
				hits.hit("delta_checked_kept")
			}
			if hadRetry {
				if _, still := modelRetry[k]; still {
					if beforeRetry.revision > revision {
						hits.hit("delta_retry_kept_revision")
					} else {
						hits.hit("delta_retry_kept_change")
					}
				} else {
					hits.hit("delta_retry_deleted")
				}
			} else {
				hits.hit("delta_retry_absent")
			}
		}

		// deltaItemNeedsUpgrade randomized sizes.
		sizeChoices := []int{-1, 0, 1, logwire.MaxItemBytes - 1, logwire.MaxItemBytes, logwire.MaxItemBytes + 1, 1 << 20}
		it := proto.Item{
			Kind:     []string{proto.KindText, proto.KindToolResult}[rapid.IntRange(0, 1).Draw(rt, "itemKind")],
			Text:     notices[rapid.IntRange(0, len(notices)-1).Draw(rt, "notice")].text,
			FullSize: sizeChoices[rapid.IntRange(0, len(sizeChoices)-1).Draw(rt, "size")],
		}
		checkUpgrade(rt, it)

		// Page.endSeq randomized.
		page := Page{Items: make([]proto.Item, 0, rapid.IntRange(0, 3).Draw(rt, "nEndItems"))}
		for i := range cap(page.Items) {
			page.Items = append(page.Items, proto.Item{Seq: rapid.IntRange(-2, 6).Draw(rt, fmt.Sprintf("endSeq%d", i))})
		}
		if rapid.Bool().Draw(rt, "hasToSeq") {
			page.ToSeq = rapidDHPtr(rapid.IntRange(-2, 6).Draw(rt, "toSeq"))
		}
		checkEnd(rt, page)

		// answerPage randomized.
		page2 := Page{
			Items:   deltaItems(rapid.IntRange(0, 4).Draw(rt, "nAnswerItems")),
			History: []string{"", "h1", "h2"}[rapid.IntRange(0, 2).Draw(rt, "answerHistory")],
			Partial: rapid.Bool().Draw(rt, "partial"),
		}
		if rapid.Bool().Draw(rt, "answerToSeq") {
			page2.ToSeq = rapidDHPtr(rapid.IntRange(0, 5).Draw(rt, "answerToSeqVal"))
		}
		if rapid.Bool().Draw(rt, "useTaker") {
			got := 0
			var gotPage Page
			raw, err := answerPage(func(p Page) { got++; gotPage = p }, page2)
			if err != nil || string(raw) != "null" || got != 1 || !reflect.DeepEqual(gotPage, page2) {
				rt.Fatalf("answerPage taker: raw=%s err=%v got=%d page=%+v", raw, err, got, gotPage)
			}
			hits.hit("answer_taken")
		} else {
			raw, err := answerPage(nil, page2)
			want, _ := json.Marshal(page2)
			if err != nil || string(raw) != string(want) {
				rt.Fatalf("answerPage encoded = %s, %v; want %s", raw, err, want)
			}
			hits.hit("answer_encoded")
		}
	})
	hits.require(t, "newest_true", "newest_false", "flight_key_distinct", "delta_checked_raised", "delta_checked_kept",
		"delta_retry_kept_revision", "delta_retry_kept_change", "delta_retry_deleted", "delta_retry_absent",
		"upgrade_sized", "upgrade_too_large", "upgrade_negative", "upgrade_notice", "upgrade_none",
		"end_seq_nil_to", "taker_absent", "answer_taken", "answer_encoded", "taker_nil")
}

func rapidDHNoticeMatches(catalog []struct {
	text  string
	match bool
}, text string) bool {
	for _, c := range catalog {
		if c.text == text {
			return c.match
		}
	}
	return false
}

// TestRapidRunHistoryDeltaFloorAndPagination covers incremental catch-up
// pagination, watermark floors, commit-pending behavior and fallback gates.
func TestRapidRunHistoryDeltaFloorAndPagination(t *testing.T) {
	ctx := context.Background()
	hits := rapidDHHits{}

	type pageSpec struct {
		page Page
	}
	buildPage := func(after, nItems int, moreAfter bool, commit *int, history string, clearFloor *int) pageSpec {
		items := make([]proto.Item, 0, nItems)
		for j := range nItems {
			seq := after + 1 + j
			items = append(items, proto.Item{ID: fmt.Sprintf("p-%d-%d", after, seq), Seq: seq, Role: "assistant", Kind: proto.KindText, Text: "delta"})
		}
		toSeq := after + nItems
		fromSeq := after
		return pageSpec{page: Page{
			Items: items, History: history, FromSeq: &fromSeq, ToSeq: &toSeq,
			MoreAfter: moreAfter, CommittedToSeq: commit, ClearFloorSeq: clearFloor,
		}}
	}
	pageJSON := func(p Page) map[string]any {
		m := map[string]any{"items": p.Items, "history": p.History, "more_after": p.MoreAfter}
		if p.FromSeq != nil {
			m["from_seq"] = *p.FromSeq
		}
		if p.ToSeq != nil {
			m["to_seq"] = *p.ToSeq
		}
		if p.CommittedToSeq != nil {
			m["committed_to_seq"] = *p.CommittedToSeq
		}
		if p.ClearFloorSeq != nil {
			m["clear_floor_seq"] = *p.ClearFloorSeq
		}
		return m
	}
	// committedPrefixOracle restates committedPersistPrefix.
	committedPrefixOracle := func(items []proto.Item, commit *int, pageEnd int) (kept []proto.Item, through int, fully bool) {
		if commit == nil {
			return items, pageEnd, true
		}
		top := 0
		for _, it := range items {
			if it.Seq <= *commit {
				kept = append(kept, it)
				if it.Seq > top {
					top = it.Seq
				}
			}
		}
		fully = *commit >= pageEnd
		if fully && pageEnd > top {
			top = pageEnd
		}
		return kept, top, fully
	}
	maxCommitOracle := func(pages []Page) *int {
		var best *int
		for _, p := range pages {
			if p.CommittedToSeq == nil {
				continue
			}
			if best == nil || *p.CommittedToSeq > *best {
				v := *p.CommittedToSeq
				best = &v
			}
		}
		return best
	}

	runCase := func(tb rapidDHTB, tail, rev int, pages []Page) {
		tb.Helper()
		c, host, node, st := newDeltaFixture(t)
		if err := st.PutConversationPage(ctx, db.ConversationPage{
			MachineID: "pc", SessionID: "s1", History: "h1", Revision: int64(rev),
			FromSeq: 0, ThroughSeq: tail, Tail: true, Items: deltaItems(tail),
		}); err != nil {
			tb.Fatalf("seed: %v", err)
		}
		host.setSession(proto.Session{SessionID: "s1", Assistant: true, Rev: int64(rev)})
		call := 0
		node.setAnswer(func(_ context.Context, _ Params) (any, error) {
			if call >= len(pages) {
				tb.Fatalf("source called past the planned pages: call %d of %d", call+1, len(pages))
			}
			p := pages[call]
			call++
			return pageJSON(p), nil
		})
		before, err := st.ConversationHistory(ctx, "pc", "s1")
		if err != nil || before == nil {
			tb.Fatalf("before history: %v", err)
		}
		st.mu.Lock()
		beforeItems := len(st.items[searchKey{"pc", "s1"}])
		st.mu.Unlock()
		res := c.runHistoryDelta(ctx, st, "pc", "s1", before)
		after, err := st.ConversationHistory(ctx, "pc", "s1")
		if err != nil || after == nil {
			tb.Fatalf("after history: %v", err)
		}
		st.mu.Lock()
		afterItems := len(st.items[searchKey{"pc", "s1"}])
		st.mu.Unlock()

		// Independent oracle over the pages.
		afterSeq := tail
		through := tail
		var items []proto.Item
		finished := false
		fallback := false
		fallbackReason := ""
		for i, p := range pages {
			if i >= historyDeltaMaxPages {
				fallback, fallbackReason = true, "too_many_pages"
				break
			}
			if p.History != "h1" || p.ClearFloorSeq != nil {
				fallback, fallbackReason = true, "history_or_clear_floor"
				break
			}
			if p.ToSeq != nil && *p.ToSeq < afterSeq {
				fallback, fallbackReason = true, "to_seq_rewind"
				break
			}
			if p.FromSeq != nil && (*p.FromSeq < 0 || *p.FromSeq != afterSeq) {
				fallback, fallbackReason = true, "from_seq_mismatch"
				break
			}
			badItem := false
			for _, it := range p.Items {
				if it.ID == "" || it.Seq <= afterSeq || (p.ToSeq != nil && it.Seq > *p.ToSeq) {
					badItem = true
					break
				}
			}
			if badItem {
				fallback, fallbackReason = true, "bad_item"
				break
			}
			end := intValue(p.ToSeq)
			for _, it := range p.Items {
				end = max(end, it.Seq)
			}
			if p.ToSeq == nil && len(p.Items) == 0 {
				end = afterSeq
			}
			if end < afterSeq {
				fallback, fallbackReason = true, "end_before_after"
				break
			}
			items = append(items, p.Items...)
			through = end
			if !p.MoreAfter {
				finished = true
				break
			}
			if end <= afterSeq {
				fallback, fallbackReason = true, "non_advancing_cursor"
				break
			}
			afterSeq = end
		}
		if !finished && !fallback {
			fallback, fallbackReason = true, "too_many_pages"
		}
		if fallback {
			if res.kind != deltaFallback {
				tb.Fatalf("pages (%s) kind = %d err=%v, want deltaFallback", fallbackReason, res.kind, res.err)
			}
			if res.updated != nil {
				tb.Fatalf("fallback returned updated history: %+v", res.updated)
			}
			if after.Revision != before.Revision || afterItems != beforeItems ||
				(after.TailSeq == nil) != (before.TailSeq == nil) ||
				(after.TailSeq != nil && *after.TailSeq != *before.TailSeq) ||
				!reflect.DeepEqual(after.Coverage, before.Coverage) {
				tb.Fatalf("fallback (%s) mutated stored history: before=%+v items=%d after=%+v items=%d",
					fallbackReason, before, beforeItems, after, afterItems)
			}
			hits.hit("fallback_" + fallbackReason)
			return
		}

		commit := maxCommitOracle(pages)
		kept, capThrough, fully := committedPrefixOracle(items, commit, through)
		commitPending := commit != nil && !fully
		if commit != nil && !fully && (len(kept) == 0 || capThrough <= tail) {
			if res.kind != deltaPersisted || res.updated != nil || res.end != tail || !res.commitPending || res.err != nil {
				tb.Fatalf("no-new-commit delta = %+v, want persisted nil updated end=%d commitPending", res, tail)
			}
			if after.Revision != before.Revision || afterItems != beforeItems {
				tb.Fatalf("no-new-commit delta wrote to store: rev %d -> %d items %d -> %d", before.Revision, after.Revision, beforeItems, afterItems)
			}
			hits.hit("delta_no_new_commit")
			return
		}
		if res.kind != deltaPersisted || res.err != nil || res.updated == nil {
			tb.Fatalf("delta result = %+v, want persisted with updated history", res)
		}
		if res.end != capThrough || res.commitPending != commitPending || res.summaryPending || res.revision != int64(rev) {
			tb.Fatalf("delta result = %+v, want end=%d commitPending=%v rev=%d", res, capThrough, commitPending, rev)
		}
		if res.page.FromSeq == nil || *res.page.FromSeq != tail || res.page.ToSeq == nil || *res.page.ToSeq != capThrough {
			tb.Fatalf("delta page bounds = %+v, want from=%d to=%d", res.page, tail, capThrough)
		}
		if len(res.page.Items) != len(kept) {
			tb.Fatalf("delta page items = %d, want %d kept", len(res.page.Items), len(kept))
		}
		for i := range kept {
			if !reflect.DeepEqual(res.page.Items[i], kept[i]) {
				tb.Fatalf("delta page item %d = %+v, want %+v", i, res.page.Items[i], kept[i])
			}
		}
		// Stored floor: tail never regresses; advances only when fully committed.
		wantTail := tail
		if fully {
			wantTail = capThrough
		}
		if after.TailSeq == nil || *after.TailSeq != wantTail {
			tb.Fatalf("stored tail = %v, want %d (fully=%v capThrough=%d)", after.TailSeq, wantTail, fully, capThrough)
		}
		if *after.TailSeq < tail {
			tb.Fatalf("stored tail regressed below %d: %d", tail, *after.TailSeq)
		}
		if afterItems != beforeItems+len(kept) {
			tb.Fatalf("stored items = %d, want %d (before %d + kept %d)", afterItems, beforeItems+len(kept), beforeItems, len(kept))
		}
		if !logread.Covers(after.Coverage, 0, capThrough) {
			tb.Fatalf("coverage %+v does not cover 0..%d", after.Coverage, capThrough)
		}
		if after.Revision != int64(rev) || after.History != "h1" {
			tb.Fatalf("stored history = rev %d history %q", after.Revision, after.History)
		}
		// Tail advanced or stayed; never lowered.
		if fully {
			hits.hit("delta_tail_advanced")
		} else {
			hits.hit("delta_tail_kept")
		}
		if commitPending {
			hits.hit("delta_commit_pending")
		} else if commit == nil {
			hits.hit("delta_no_watermark")
		} else {
			hits.hit("delta_fully_committed")
		}
		if len(pages) > 1 && commit != nil {
			hits.hit("delta_multipage_watermark")
		}
		if len(pages) == 1 {
			hits.hit("delta_single_page")
		}
		if len(items) == 0 {
			hits.hit("delta_empty_items")
		}
		// A second catch-up seeing a rewind falls back and never lowers the floor.
		call = 0
		node.setAnswer(func(_ context.Context, p Params) (any, error) {
			after := intValue(p.After)
			return pageJSON(Page{Items: []proto.Item{}, History: "h1", FromSeq: &after, ToSeq: rapidDHPtr(after - 1), MoreAfter: false}), nil
		})
		rewind := c.runHistoryDelta(ctx, st, "pc", "s1", after)
		if rewind.kind != deltaFallback {
			tb.Fatalf("rewind delta = %+v, want fallback", rewind)
		}
		again, _ := st.ConversationHistory(ctx, "pc", "s1")
		if again.TailSeq == nil || *again.TailSeq < wantTail {
			tb.Fatalf("rewind lowered tail %d -> %v", wantTail, again.TailSeq)
		}
		hits.hit("delta_rewind_fallback")
	}

	// Deterministic witnesses: valid pages (no watermark, partial, fully
	// committed, empty page, multi-page max watermark) and each fallback gate.
	runCase(t, 2, 10, []Page{buildPage(2, 2, false, nil, "h1", nil).page})
	runCase(t, 2, 11, []Page{buildPage(2, 2, false, rapidDHPtr(3), "h1", nil).page})
	runCase(t, 2, 12, []Page{buildPage(2, 2, false, rapidDHPtr(4), "h1", nil).page})
	runCase(t, 2, 13, []Page{buildPage(2, 0, false, rapidDHPtr(2), "h1", nil).page})
	runCase(t, 2, 14, []Page{buildPage(2, 1, true, rapidDHPtr(2), "h1", nil).page, buildPage(3, 2, false, rapidDHPtr(5), "h1", nil).page})
	runCase(t, 2, 15, []Page{buildPage(2, 1, false, rapidDHPtr(2), "h1", nil).page})
	// Fallback witnesses.
	runCase(t, 2, 20, []Page{buildPage(2, 1, false, nil, "h2", nil).page})
	runCase(t, 2, 21, []Page{buildPage(2, 1, false, nil, "h1", rapidDHPtr(1)).page})
	p1 := buildPage(2, 0, false, nil, "h1", nil).page
	p1.ToSeq = rapidDHPtr(1)
	runCase(t, 2, 22, []Page{p1})
	p1 = buildPage(2, 1, false, nil, "h1", nil).page
	p1.FromSeq = rapidDHPtr(3)
	runCase(t, 2, 23, []Page{p1})
	p1 = buildPage(2, 1, false, nil, "h1", nil).page
	p1.FromSeq = rapidDHPtr(-1)
	runCase(t, 2, 24, []Page{p1})
	p1 = buildPage(2, 1, false, nil, "h1", nil).page
	p1.Items[0].ID = ""
	runCase(t, 2, 25, []Page{p1})
	p1 = buildPage(2, 1, false, nil, "h1", nil).page
	p1.Items[0].Seq = 2
	runCase(t, 2, 26, []Page{p1})
	p1 = buildPage(2, 1, false, nil, "h1", nil).page
	p1.ToSeq = rapidDHPtr(3)
	p1.Items[0].Seq = 4
	runCase(t, 2, 27, []Page{p1})
	p1 = buildPage(2, 0, true, nil, "h1", nil).page
	runCase(t, 2, 28, []Page{p1})
	runCase(t, 2, 29, []Page{buildPage(2, 1, true, nil, "h1", nil).page, buildPage(3, 1, true, nil, "h1", nil).page, buildPage(4, 1, false, nil, "h1", nil).page})

	// Randomized valid pages.
	rapid.Check(t, func(rt *rapid.T) {
		tail := rapid.IntRange(1, 5).Draw(rt, "tail")
		rev := rapid.IntRange(1, 30).Draw(rt, "rev")
		nPages := rapid.IntRange(1, 2).Draw(rt, "nPages")
		after := tail
		pages := make([]Page, 0, nPages)
		for i := range nPages {
			nItems := rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("nItems%d", i))
			if i < nPages-1 && nItems == 0 {
				nItems = 1
			}
			var commit *int
			if rapid.Bool().Draw(rt, fmt.Sprintf("hasCommit%d", i)) {
				commit = rapidDHPtr(rapid.IntRange(0, tail+nPages*2+2).Draw(rt, fmt.Sprintf("commit%d", i)))
			}
			more := i < nPages-1
			p := buildPage(after, nItems, more, commit, "h1", nil).page
			pages = append(pages, p)
			after += nItems
		}
		runCase(rt, tail, rev, pages)
	})

	// Randomized fallback defects.
	rapid.Check(t, func(rt *rapid.T) {
		tail := rapid.IntRange(1, 5).Draw(rt, "tail")
		rev := rapid.IntRange(1, 30).Draw(rt, "rev")
		kind := rapid.IntRange(0, 9).Draw(rt, "defect")
		after := tail
		pages := []Page{buildPage(after, 1, false, nil, "h1", nil).page}
		switch kind {
		case 0:
			pages[0].History = "h2"
		case 1:
			pages[0].ClearFloorSeq = rapidDHPtr(1)
		case 2:
			pages[0] = buildPage(after, 0, false, nil, "h1", nil).page
			pages[0].ToSeq = rapidDHPtr(after - 1)
		case 3:
			pages[0].FromSeq = rapidDHPtr(after + 1)
		case 4:
			pages[0].FromSeq = rapidDHPtr(-1)
		case 5:
			pages[0].Items[0].ID = ""
		case 6:
			pages[0].Items[0].Seq = after
		case 7:
			pages[0].ToSeq = rapidDHPtr(after + 1)
			pages[0].Items[0].Seq = after + 2
		case 8:
			pages[0] = buildPage(after, 0, true, nil, "h1", nil).page
		case 9:
			pages = []Page{
				buildPage(after, 1, true, nil, "h1", nil).page,
				buildPage(after+1, 1, true, nil, "h1", nil).page,
				buildPage(after+2, 1, false, nil, "h1", nil).page,
			}
		}
		runCase(rt, tail, rev, pages)
	})
	hits.require(t, "delta_no_watermark", "delta_fully_committed", "delta_commit_pending", "delta_no_new_commit",
		"delta_multipage_watermark", "delta_single_page", "delta_empty_items", "delta_tail_advanced", "delta_tail_kept",
		"delta_rewind_fallback", "fallback_history_or_clear_floor", "fallback_to_seq_rewind", "fallback_from_seq_mismatch",
		"fallback_bad_item", "fallback_non_advancing_cursor", "fallback_too_many_pages")
}
