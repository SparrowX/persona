package views

import (
	"context"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// fakeTimelineRecoveryStore implements both the ordinary judgment store and the recovery
// recoverer. Its recovery read returns the items inside each requested seq span, mirroring
// db.TimelineTurnJudgmentRecovery without a database.
type fakeTimelineRecoveryStore struct {
	oldRows       map[proto.UserInputItemID]db.TimelineTurnJudgment
	items         []proto.Item
	moved         []db.TimelineTurnJudgment
	recoveryCalls int
}

func (f *fakeTimelineRecoveryStore) TimelineTurnJudgments(context.Context, wireids.MachineID, wireids.SessionID, string) (map[proto.UserInputItemID]db.TimelineTurnJudgment, error) {
	return map[proto.UserInputItemID]db.TimelineTurnJudgment{}, nil
}

func (f *fakeTimelineRecoveryStore) UpsertTimelineTurnJudgments(context.Context, []db.TimelineTurnJudgment) error {
	return nil
}

func (f *fakeTimelineRecoveryStore) PruneTimelineTurnJudgments(context.Context, time.Time) (int64, error) {
	return 0, nil
}

func (f *fakeTimelineRecoveryStore) TimelineTurnJudgmentRecovery(_ context.Context, _ wireids.MachineID, _ wireids.SessionID, _ string, _ int, _ string, windows []db.TimelineTurnJudgmentWindow) (map[proto.UserInputItemID]db.TimelineTurnJudgment, []proto.Item, error) {
	f.recoveryCalls++
	allowed := map[proto.UserInputItemID]bool{}
	for _, w := range windows {
		allowed[w.ItemID] = true
	}
	found := map[proto.UserInputItemID]db.TimelineTurnJudgment{}
	for id, row := range f.oldRows {
		if allowed[id] {
			found[id] = row
		}
	}
	var got []proto.Item
	seen := map[string]bool{}
	for _, w := range windows {
		for _, it := range f.items {
			if it.Seq >= w.FromSeq && it.Seq <= w.ThroughSeq {
				key := strconv.Itoa(it.Seq) + "|" + it.ID
				if seen[key] {
					continue
				}
				seen[key] = true
				got = append(got, it)
			}
		}
	}
	sort.SliceStable(got, func(i, j int) bool { return got[i].Seq < got[j].Seq })
	return found, got, nil
}

func (f *fakeTimelineRecoveryStore) MoveTimelineTurnJudgments(_ context.Context, _ string, rows []db.TimelineTurnJudgment) error {
	f.moved = append(f.moved, rows...)
	return nil
}

func newRecoveryTestComponent() *Component {
	return New(&timelineCacheHost{life: context.Background(), history: "current-history", fp: "fp"})
}

// seedRecoveryRows builds a correct ContentHash for every extracted turn in items, in the
// same way the PostgreSQL recovery fixture seeds its old judgments.
func seedRecoveryRows(t *testing.T, items []proto.Item, marked map[int][]string) (map[proto.UserInputItemID]db.TimelineTurnJudgment, []timelineTurnMaterial) {
	t.Helper()
	turns := extractTimelineImportanceTurns(items)
	valid := map[proto.UserInputItemID]db.TimelineTurnJudgment{}
	rows := map[proto.UserInputItemID]db.TimelineTurnJudgment{}
	for i, turn := range turns {
		marks := marked[i]
		reason := ""
		if len(marks) > 0 {
			reason = "chosen"
		}
		row := db.TimelineTurnJudgment{
			History:       "old-history",
			ItemID:        turn.item,
			Seq:           turn.seq,
			ContentHash:   timelineContextKey(turns, i, valid, nil),
			PromptVersion: TimelineImportancePromptVer,
			ModelFP:       "fp",
			Marks:         marks,
			Reason:        reason,
			JudgedAt:      time.Now().UTC().Add(-time.Hour),
		}
		rows[turn.item] = row
		valid[turn.item] = row
	}
	return rows, turns
}

// TestTimelineRecoveryCurrentRowAfterMissingCandidate guards the outer type-assertion ok
// from being reused by a candidate lookup: a window whose candidate is absent must not leave
// ok=false and skip a later already-current window that a dependent window needs as predecessor.
func TestTimelineRecoveryCurrentRowAfterMissingCandidate(t *testing.T) {
	var items []proto.Item
	for i := 0; i < 5; i++ {
		items = append(items,
			proto.Item{ID: "u" + strconv.Itoa(i) + "#0", Seq: 2*i + 1, Role: "user", Kind: proto.KindText, Text: "question " + strconv.Itoa(i)},
			proto.Item{ID: "a" + strconv.Itoa(i) + "#0", Seq: 2*i + 2, Role: "assistant", Kind: proto.KindText, Text: "answer " + strconv.Itoa(i)},
		)
	}
	rows, turns := seedRecoveryRows(t, items, map[int][]string{3: {proto.MarkDecision}, 4: {proto.MarkConclusion}})
	if len(turns) != 5 {
		t.Fatalf("fixture extracted %d turns, want 5", len(turns))
	}

	store := &fakeTimelineRecoveryStore{
		items:   items,
		oldRows: map[proto.UserInputItemID]db.TimelineTurnJudgment{turns[4].item: rows[turns[4].item]},
	}
	// Current token already holds the empty predecessors and the middle marked turn.
	cached := map[proto.UserInputItemID]db.TimelineTurnJudgment{
		turns[1].item: {ItemID: turns[1].item, PromptVersion: TimelineImportancePromptVer, ModelFP: "fp"},
		turns[2].item: {ItemID: turns[2].item, PromptVersion: TimelineImportancePromptVer, ModelFP: "fp"},
		turns[3].item: rows[turns[3].item],
	}
	lastSeq := items[len(items)-1].Seq
	job := timelineImportanceJob{machine: "m", session: "s", recover: []db.TimelineTurnJudgmentWindow{
		// Earlier window whose old candidate is missing: leaves the reused ok=false on the old code.
		{ItemID: turns[0].item, FromSeq: turns[0].seq, ThroughSeq: turns[1].seq - 1, Turns: 1},
		// Already-current marked turn B; its two predecessors are the empty current rows.
		{ItemID: turns[3].item, FromSeq: turns[1].seq, ThroughSeq: turns[4].seq - 1, Turns: 3},
		// Old marked turn C that depends on B.
		{ItemID: turns[4].item, FromSeq: turns[2].seq, ThroughSeq: lastSeq, Turns: 3},
	}}
	c := newRecoveryTestComponent()
	changed, failed := c.recoverTimelineJudgments(context.Background(), store, job, "current-history", "fp", cached)
	if failed {
		t.Fatal("recovery reported failure")
	}
	if !changed {
		t.Fatal("recovery did not report a change")
	}
	if len(store.moved) != 1 || store.moved[0].ItemID != turns[4].item {
		t.Fatalf("moved rows = %+v, want only dependent turn %s", store.moved, turns[4].item)
	}
}

// emptyTurnScenario builds P0, an empty turn (image-only or completed silent supervision), P1,
// and the marked target T followed by a boundary turn, assigning sequential seqs.
func emptyTurnScenario(t *testing.T, kind string) []proto.Item {
	t.Helper()
	type spec struct {
		id   string
		role string
		kind string
		text string
	}
	seq := 0
	next := func() int { seq++; return seq }
	item := func(s spec) proto.Item {
		return proto.Item{ID: s.id, Seq: next(), Role: s.role, Kind: s.kind, Text: s.text}
	}
	var items []proto.Item
	items = append(items,
		item(spec{"p0#0", "user", proto.KindText, "question zero"}),
		item(spec{"a0#0", "assistant", proto.KindText, "answer zero"}),
	)
	switch kind {
	case "image_only":
		items = append(items, item(spec{"e#0", "user", proto.KindImage, ""}))
		items = append(items, item(spec{"e-answer", "assistant", proto.KindText, ""}))
	case "silent_supervision":
		items = append(items, item(spec{"e#0", "user", proto.KindText, prompts.MessageSourceText("Check the work", &proto.MessageSource{Kind: proto.SourceSupervision})}))
		items = append(items, proto.Item{ID: "finish-use", Seq: next(), Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "finish", ToolName: "mcp__persona__supervision_finish"})
		items = append(items, proto.Item{ID: "finish-result", Seq: next(), Role: "user", Kind: proto.KindToolResult, ToolUseID: "finish", Text: `{"visibility":"silent","summary":"Handled."}`})
	default:
		t.Fatalf("unknown empty turn kind %q", kind)
	}
	items = append(items,
		item(spec{"p1#0", "user", proto.KindText, "question one"}),
		item(spec{"a1#0", "assistant", proto.KindText, "answer one"}),
		item(spec{"t#0", "user", proto.KindText, "question target"}),
		item(spec{"at#0", "assistant", proto.KindText, "answer target"}),
		item(spec{"next#0", "user", proto.KindText, "next question"}),
		item(spec{"anext#0", "assistant", proto.KindText, "next answer"}),
	)
	return items
}

func itemSeq(items []proto.Item, id string) int {
	for _, it := range items {
		if it.ID == id {
			return it.Seq
		}
	}
	return 0
}

// TestTimelineRecoverySpanAcrossEmptyTurns checks that a marked turn whose two non-empty
// predecessors sit beyond an image-only or silent-supervision empty turn still recovers, because
// the read span is resolved against the same filtered turn set used for validation.
func TestTimelineRecoverySpanAcrossEmptyTurns(t *testing.T) {
	for _, kind := range []string{"image_only", "silent_supervision"} {
		t.Run(kind, func(t *testing.T) {
			items := emptyTurnScenario(t, kind)
			rows, turns := seedRecoveryRows(t, items, map[int][]string{2: {proto.MarkDecision}})
			var target timelineTurnMaterial
			targetIdx := -1
			for i, turn := range turns {
				if turn.item == "t#0" {
					target, targetIdx = turn, i
				}
			}
			if targetIdx < 2 {
				t.Fatalf("target t#0 not found with two predecessors in turns %+v", turns)
			}
			// The position-built seed window starts at the empty turn and ends before the boundary.
			emptyStart := itemSeq(items, "e#0")
			through := itemSeq(items, "next#0") - 1
			seedFrom := sort.Search(len(items), func(i int) bool { return items[i].Seq >= emptyStart })
			seedThrough := sort.Search(len(items), func(i int) bool { return items[i].Seq > through })
			seedTurns := extractTimelineImportanceTurns(items[seedFrom:seedThrough])
			if len(seedTurns) >= 3 {
				t.Fatalf("fixture no longer reproduces the gap: seed span yields %d turns", len(seedTurns))
			}
			if len(seedTurns) == 0 || seedTurns[len(seedTurns)-1].item != target.item {
				t.Fatalf("seed span last turn = %+v, want target %s", seedTurns, target.item)
			}

			store := &fakeTimelineRecoveryStore{items: items, oldRows: rows}
			// List the two predecessor turns too so their earlier-token rows are returned as
			// context evidence, exactly as production windows cover every old position.
			windows := []db.TimelineTurnJudgmentWindow{{
				ItemID: target.item, FromSeq: emptyStart, ThroughSeq: through, Turns: 3,
			}}
			for _, pred := range turns[targetIdx-2 : targetIdx] {
				windows = append(windows, db.TimelineTurnJudgmentWindow{
					ItemID: pred.item, FromSeq: pred.seq, ThroughSeq: through, Turns: 2,
				})
			}
			job := timelineImportanceJob{machine: "m", session: "s", recover: windows}
			c := newRecoveryTestComponent()
			changed, failed := c.recoverTimelineJudgments(context.Background(), store, job, "current-history", "fp", map[proto.UserInputItemID]db.TimelineTurnJudgment{})
			if failed {
				t.Fatal("recovery reported failure")
			}
			if store.recoveryCalls < 2 {
				t.Fatalf("empty span used %d recovery reads, want a widened re-read", store.recoveryCalls)
			}
			if !changed || len(store.moved) != 1 || store.moved[0].ItemID != target.item {
				t.Fatalf("changed=%v moved=%+v, want target %s moved across the empty turn", changed, store.moved, target.item)
			}
		})
	}
}
