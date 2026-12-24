package views

import (
	"context"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

// timelineJudgmentRecoverer reads earlier marked judgments and the exact current windows needed to validate them.
type timelineJudgmentRecoverer interface {
	TimelineTurnJudgmentRecovery(ctx context.Context, machine wireids.MachineID, session wireids.SessionID, history string, promptVersion int, modelFP string, windows []db.TimelineTurnJudgmentWindow) (map[proto.UserInputItemID]db.TimelineTurnJudgment, []proto.Item, error)
	MoveTimelineTurnJudgments(ctx context.Context, history string, rows []db.TimelineTurnJudgment) error
}

var _ timelineJudgmentRecoverer = (*db.DB)(nil)

func timelineRecoveryJobWindows(inputs []proto.UserInputPosition, judged map[proto.UserInputItemID]db.TimelineTurnJudgment, skipped func(proto.UserInputItemID) bool) []db.TimelineTurnJudgmentWindow {
	var genuine []proto.UserInputPosition
	for _, p := range inputs {
		if p.Origin == "" && p.ID != "" {
			genuine = append(genuine, p)
		}
	}
	cut := max(0, len(genuine)-timelineImportanceBackfillMax)
	var out []db.TimelineTurnJudgmentWindow
	for i, p := range genuine[:cut] {
		id := proto.UserInputItemID(p.ID)
		if row, ok := judged[id]; (ok && row.PromptVersion == TimelineImportancePromptVer) || skipped(id) {
			continue
		}
		from := max(0, i-2)
		out = append(out, db.TimelineTurnJudgmentWindow{
			ItemID: id, FromSeq: genuine[from].Seq, ThroughSeq: genuine[i+1].Seq - 1, Turns: i - from + 1,
		})
	}
	return out
}

// timelineRecoveryContextTurns is the target plus the two non-empty predecessors its source
// and context hashes cover (see timelinePrevKey).
const timelineRecoveryContextTurns = 3

// timelineRecoveryWindowRow resolves the row a window validates: a current-token cached row
// wins; otherwise the earlier-token candidate from the recovery read. The boolean found is
// local to this lookup so it never reuses the type-assertion ok of the recoverer store.
func timelineRecoveryWindowRow(w db.TimelineTurnJudgmentWindow, cached, candidates map[proto.UserInputItemID]db.TimelineTurnJudgment, modelFP string) (row db.TimelineTurnJudgment, current, found bool) {
	row, current = cached[w.ItemID]
	if current {
		if row.PromptVersion != TimelineImportancePromptVer || row.ModelFP != modelFP {
			return db.TimelineTurnJudgment{}, true, false
		}
		return row, true, len(filterModelImportanceMarks(row.Marks)) > 0
	}
	candidate, ok := candidates[w.ItemID]
	if !ok || len(filterModelImportanceMarks(candidate.Marks)) == 0 {
		return db.TimelineTurnJudgment{}, false, false
	}
	return candidate, false, true
}

// timelineRecoverySpanTurns extracts the non-empty turns a seq span yields. Empty turns
// (image-only rounds, completed silent supervision rounds) are filtered by the same rule the
// original judgment used.
func timelineRecoverySpanTurns(items []proto.Item, fromSeq, throughSeq int) []timelineTurnMaterial {
	from := sort.Search(len(items), func(i int) bool { return items[i].Seq >= fromSeq })
	through := sort.Search(len(items), func(i int) bool { return items[i].Seq > throughSeq })
	if from >= through {
		return nil
	}
	return extractTimelineImportanceTurns(items[from:through])
}

// timelineRecoverySpanReady reports whether the span already rebuilds the target with its two
// non-empty predecessors, or has reached the first stored sequence so no earlier turn exists.
// A target absent from the span cannot be fixed by extending left and is not reported ready
// here; the caller skips it.
func timelineRecoverySpanReady(turns []timelineTurnMaterial, itemID proto.UserInputItemID, fromSeq int) bool {
	if len(turns) == 0 || turns[len(turns)-1].item != itemID {
		return true
	}
	return len(turns) >= timelineRecoveryContextTurns || fromSeq <= 1
}

// mergeTimelineRecoveryItems unions items from repeated recovery reads, dropping the overlap
// duplicate rows so extraction never sees the same turn twice.
func mergeTimelineRecoveryItems(dst, src []proto.Item) []proto.Item {
	type itemKey struct {
		seq int
		id  string
	}
	seen := make(map[itemKey]struct{}, len(dst)+len(src))
	out := make([]proto.Item, 0, len(dst)+len(src))
	for _, it := range dst {
		key := itemKey{it.Seq, it.ID}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, it)
	}
	for _, it := range src {
		key := itemKey{it.Seq, it.ID}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, it)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	return out
}

// recoverTimelineJudgments validates marked rows outside the ordinary 40-turn read against the current turns and their
// two predecessors. It moves only exact matches. Ordinary empty judgments stay where they are: they have no highlight
// to restore and are not worth reading old bodies for.
func (c *Component) recoverTimelineJudgments(ctx context.Context, jst timelineTurnJudgmentStore, job timelineImportanceJob, history, modelFP string, cached map[proto.UserInputItemID]db.TimelineTurnJudgment) (changed, failed bool) {
	store, ok := jst.(timelineJudgmentRecoverer)
	if !ok || len(job.recover) == 0 || modelFP == "" || c.timelineImportanceWorkers.timelineRecoveryDone(job.machine, job.session, history) {
		return false, false
	}
	if cached == nil {
		cached = map[proto.UserInputItemID]db.TimelineTurnJudgment{}
	}
	windows := slices.Clone(job.recover)
	sort.SliceStable(windows, func(i, j int) bool { return windows[i].FromSeq < windows[j].FromSeq })
	seen := map[proto.UserInputItemID]bool{}
	windows = slices.DeleteFunc(windows, func(w db.TimelineTurnJudgmentWindow) bool {
		if seen[w.ItemID] {
			return true
		}
		seen[w.ItemID] = true
		return false
	})
	candidates, items, err := store.TimelineTurnJudgmentRecovery(ctx, job.machine, job.session, history, TimelineImportancePromptVer, modelFP, windows)
	if err != nil {
		c.host.Logf("timeline importance: recover judgments of %s: %v", textfmt.Short(string(job.session)), err)
		c.timelineImportanceWorkers.noteFailure(job.machine, job.session, time.Now())
		return false, true
	}

	// Windows are counted in user positions, but validation counts non-empty turns. A span
	// that contains an image-only or silent round therefore yields fewer turns than the
	// position count and its target hash is rebuilt without the true second predecessor.
	// Extend each affected span backward (doubling the covered range each round) until it
	// reaches two non-empty predecessors or the history start. Content hashes stay the strict
	// gate, so reading extra earlier turns can never move an edited, removed, or forked row.
	fromSeq := make(map[proto.UserInputItemID]int, len(windows))
	for _, w := range windows {
		fromSeq[w.ItemID] = w.FromSeq
	}
	for {
		var need []db.TimelineTurnJudgmentWindow
		for _, w := range windows {
			_, current, usable := timelineRecoveryWindowRow(w, cached, candidates, modelFP)
			// The store only reads spans for earlier-token candidates; a current row's turns
			// arrive through the overlapping spans of those old candidates.
			if !usable || current {
				continue
			}
			fs := fromSeq[w.ItemID]
			turns := timelineRecoverySpanTurns(items, fs, w.ThroughSeq)
			if timelineRecoverySpanReady(turns, w.ItemID, fs) || fs <= 1 {
				continue
			}
			span := w.ThroughSeq - fs + 1
			if span < 1 {
				span = 1
			}
			fs = max(1, fs-span)
			fromSeq[w.ItemID] = fs
			need = append(need, db.TimelineTurnJudgmentWindow{ItemID: w.ItemID, FromSeq: fs, ThroughSeq: w.ThroughSeq, Turns: w.Turns})
		}
		if len(need) == 0 {
			break
		}
		moreCandidates, moreItems, err := store.TimelineTurnJudgmentRecovery(ctx, job.machine, job.session, history, TimelineImportancePromptVer, modelFP, need)
		if err != nil {
			c.host.Logf("timeline importance: recover judgments of %s: %v", textfmt.Short(string(job.session)), err)
			c.timelineImportanceWorkers.noteFailure(job.machine, job.session, time.Now())
			return false, true
		}
		for id, row := range moreCandidates {
			candidates[id] = row
		}
		items = mergeTimelineRecoveryItems(items, moreItems)
	}

	valid := map[proto.UserInputItemID]db.TimelineTurnJudgment{}
	var taken []db.TimelineTurnJudgment
	for _, w := range windows {
		row, current, usable := timelineRecoveryWindowRow(w, cached, candidates, modelFP)
		if !usable {
			continue
		}
		turns := timelineRecoverySpanTurns(items, fromSeq[w.ItemID], w.ThroughSeq)
		if len(turns) == 0 || turns[len(turns)-1].item != w.ItemID {
			continue
		}
		idx := len(turns) - 1
		var borrowed []proto.UserInputItemID
		for _, turn := range turns[:idx] {
			if _, ok := valid[turn.item]; ok {
				continue
			}
			previous, ok := cached[turn.item]
			if !ok {
				previous, ok = candidates[turn.item]
			}
			// An empty judgment changes the presence bits but not the words sent to the model. The candidate's own source
			// hash checks this turn's current words, so the empty row is safe to use as that evidence.
			if ok && previous.PromptVersion == TimelineImportancePromptVer && previous.ModelFP == modelFP && len(previous.Marks) == 0 {
				valid[turn.item] = previous
				borrowed = append(borrowed, turn.item)
			}
		}
		matches := timelineRecoveryMatch(turns, idx, row, valid)
		for _, id := range borrowed {
			delete(valid, id)
		}
		if !matches {
			continue
		}
		valid[w.ItemID] = row
		if current {
			continue
		}
		row.Seq = turns[idx].seq
		taken = append(taken, row)
	}
	if len(taken) > 0 {
		if err := store.MoveTimelineTurnJudgments(ctx, history, taken); err != nil {
			c.host.Logf("timeline importance: recover judgments of %s: %v", textfmt.Short(string(job.session)), err)
			c.timelineImportanceWorkers.noteFailure(job.machine, job.session, time.Now())
			return false, true
		}
		for _, row := range taken {
			row.History = history
			cached[row.ItemID] = row
		}
	}
	done := c.timelineImportanceWorkers.noteTimelineRecovery(job.machine, job.session, history)
	return len(taken) > 0 || done, false
}

func timelineRecoveryMatch(turns []timelineTurnMaterial, idx int, row db.TimelineTurnJudgment, valid map[proto.UserInputItemID]db.TimelineTurnJudgment) bool {
	return strings.HasPrefix(row.ContentHash, turns[idx].hash+":") && timelineContextMatches(turns, idx, valid, row.ContentHash)
}
