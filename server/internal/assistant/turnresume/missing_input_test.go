package turnresume

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// unreadInput is a turn whose input the transcript does not show: it was accepted
// shortly before the restart and may still be waiting to be delivered again.
func unreadInput(started time.Time) (h *resumeHarness, delivered []proto.Item) {
	h = longTurn(started, 2*time.Minute, time.Minute)
	delivered = h.fh.items
	h.fh.items = []proto.Item{{ID: "u0#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "earlier question", TS: started.Add(-time.Hour)},
		{ID: "a0#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "earlier answer", TS: started.Add(-time.Hour)}}
	return h, delivered
}

// pass moves the ledger's clock for the turn back by d.
func (h *resumeHarness) pass(d time.Duration) {
	row := h.fs.rows[rapidOwnerID]
	row.UpdatedAt = row.UpdatedAt.Add(-d)
}

func TestSweepWaitsForUnreadInputToBeDelivered(t *testing.T) {
	started := time.Now()
	h, delivered := unreadInput(started)
	h.sweepTwice(t, started)
	h.pass(turnResumeInputGrace / 2)
	h.sweepTwice(t, started)
	h.expect(t, db.TurnPending, 0, 0)

	// The delivery reaches the transcript and the model answers it.
	h.fh.items = append(h.fh.items, delivered...)
	h.fh.items = append(h.fh.items, proto.Item{ID: "a2#0", Seq: 13, Role: "assistant", Kind: proto.KindText, Text: "final answer", TS: started.Add(time.Minute)})
	h.pass(turnResumeInputGrace)
	h.sweepTwice(t, started)
	h.expect(t, db.TurnDone, 0, 0)
}

func TestSweepNotifiesOnceWhenUnreadInputStaysMissing(t *testing.T) {
	started := time.Now()
	h, _ := unreadInput(started)
	h.sweepTwice(t, started)
	h.expect(t, db.TurnPending, 0, 0)
	h.pass(turnResumeInputGrace + time.Second)
	h.sweepTwice(t, started)
	h.expect(t, db.TurnNeedsManual, 0, 1)
}

// The wait is recorded with the turn: another restart neither starts it over, even once
// the input is older than the activity window, nor repeats the notice.
func TestSweepUnreadInputWaitSurvivesRestarts(t *testing.T) {
	started := time.Now()
	h, _ := unreadInput(started)
	h.sweepTwice(t, started)
	h.expect(t, db.TurnPending, 0, 0)

	second := started.Add(turnResumeMaxIdle)
	h.pass(turnResumeInputGrace + time.Second)
	h.sweepTwice(t, second)
	h.expect(t, db.TurnNeedsManual, 0, 1)
	h.sweepTwice(t, second.Add(time.Minute))
	h.expect(t, db.TurnNeedsManual, 0, 1)
}

func TestSweepUnreadInputYieldsToOwner(t *testing.T) {
	for name, edit := range map[string]func(*resumeHarness){
		"stop":      func(h *resumeHarness) { h.fs.stopGen++ },
		"new input": func(h *resumeHarness) { h.fs.ownerGen++; h.fs.latest = "owner-msg-2" },
	} {
		t.Run(name, func(t *testing.T) {
			started := time.Now()
			h, _ := unreadInput(started)
			h.sweepTwice(t, started)
			edit(h)
			h.pass(turnResumeInputGrace + time.Second)
			h.sweepTwice(t, started)
			h.expect(t, db.TurnCancelled, 0, 0)
		})
	}
}

// The page clips a long first row after an engine switch inside its handoff, so neither the
// delivery id nor the clipped text identifies the input. Its full text does.
func TestSweepSettlesAnsweredInputBehindHandoff(t *testing.T) {
	started := time.Now()
	h, delivered := unreadInput(started)
	full := delivered[0]
	full.ClientMsgID = ""
	full.Text = prompts.RenderSegmentHandoff(prompts.SegmentHandoff{Language: "en", Summary: strings.Repeat("background ", 900)}) + "\ncheck logs"
	clipped := full
	clipped.Text, clipped.FullSize = full.Text[:4096], len(full.Text)
	h.fh.fullItems = map[string]proto.Item{full.ID: full}
	h.fh.items = []proto.Item{clipped, {ID: "a2#0", Seq: 13, Role: "assistant", Kind: proto.KindText, Text: "final answer", TS: started.Add(-time.Minute)}}
	// Later rounds of Persona's own must not use up the full-text reads.
	for i := range maxHydrateUserItems + 1 {
		h.fh.items = append(h.fh.items, proto.Item{ID: fmt.Sprintf("s%d#0", i), Seq: 20 + i, Role: "user", Kind: proto.KindText,
			Text: "report", FullSize: 9000, Source: &proto.MessageSource{Kind: proto.SourceSupervision}, TS: started.Add(-time.Second)})
	}
	h.sweepTwice(t, started)
	h.expect(t, db.TurnDone, 0, 0)
}

// Whatever keeps an input from being identified, a finished answer after it means nothing
// was interrupted.
func TestSweepNeverNotifiesWhenAnAnswerFollowed(t *testing.T) {
	started := time.Now()
	h, _ := unreadInput(started)
	h.fh.items = append(h.fh.items,
		proto.Item{ID: "u5#0", Seq: 30, Role: "user", Kind: proto.KindText, Text: "reworded by the runtime", TS: started.Add(-90 * time.Second)},
		proto.Item{ID: "a5#0", Seq: 31, Role: "assistant", Kind: proto.KindText, Text: "answer", TS: started.Add(-time.Minute)})
	h.sweepTwice(t, started)
	h.pass(turnResumeInputGrace + time.Second)
	h.sweepTwice(t, started)
	h.expect(t, db.TurnNeedsManual, 0, 0)
}

func TestSweepDoesNotResumeKilledCommand(t *testing.T) {
	started := time.Now()
	h := longTurn(started, 5*time.Minute, time.Minute)
	code := 137
	h.fh.items = append(h.fh.items,
		proto.Item{ID: "b#0", Seq: 13, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "b", ToolName: "Bash", TS: started.Add(-30 * time.Second)},
		proto.Item{ID: "br#0", Seq: 14, Role: "user", Kind: proto.KindToolResult, ToolUseID: "b", IsError: true, TS: started.Add(-time.Second),
			Text: "Exit code 137", Outcome: &proto.ToolOutcome{Status: proto.OutcomeFailed, ExitCode: &code}})
	h.sweepTwice(t, started)
	h.expect(t, db.TurnNeedsManual, 0, 1)
}
