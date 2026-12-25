package turnresume

import (
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

func TestSweepNotifiesOnlyWithinADay(t *testing.T) {
	started := time.Now()
	for _, tc := range []struct {
		idle    time.Duration
		notices int
	}{{23 * time.Hour, 1}, {25 * time.Hour, 0}} {
		// The turn's last activity counts, not when its input was admitted.
		h := longTurn(started, tc.idle+5*time.Hour, tc.idle)
		h.sweepTwice(t, started)
		h.expect(t, db.TurnNeedsManual, 0, tc.notices)

		h, _ = unreadInput(started)
		h.fs.rows[rapidOwnerID].CreatedAt = started.Add(-tc.idle)
		for i := range h.fh.items { // the earlier exchange ended before this input
			h.fh.items[i].TS = started.Add(-tc.idle - time.Hour)
		}
		h.sweepTwice(t, started)
		h.pass(turnResumeInputGrace + time.Second)
		h.sweepTwice(t, started)
		h.expect(t, db.TurnNeedsManual, 0, tc.notices)
	}
}

// A computer that comes back days later, under a manager started before it went away, must
// not have its old turn continued or reported.
func TestSweepSettlesTurnFirstReadableAfterADay(t *testing.T) {
	started := time.Now().Add(-25 * time.Hour)
	h := longTurn(started, 5*time.Minute, time.Minute)
	h.sweepTwice(t, started)
	h.expect(t, db.TurnNeedsManual, 0, 0)

	h = longTurn(started, 5*time.Minute, time.Minute)
	row := h.fs.rows[rapidOwnerID]
	row.State, row.AutoResumeCount, row.ClaimToken = db.TurnResuming, 1, "token"
	expired := started
	row.ClaimExpiresAt = &expired
	h.sweepTwice(t, started)
	h.expect(t, db.TurnNeedsManual, 0, 0)
}

// The first scan after an upgrade can find a backlog. It is settled once, without a word.
func TestSweepSettlesOldBacklogSilentlyOnce(t *testing.T) {
	started := time.Now()
	h := longTurn(started, 30*time.Hour, 26*time.Hour)
	first := h.row()
	for i := range turnResumeBatch + 9 {
		row := first
		row.ClientMsgID = fmt.Sprintf("old-%02d", i)
		h.fs.rows[row.ClientMsgID] = &row
	}
	open := func() (n int) {
		rows, err := h.fs.RecoverableTurns(t.Context(), "", "", 0)
		if err != nil {
			t.Fatal(err)
		}
		return len(rows)
	}
	for range 2 {
		h.comp.Sweep(t.Context(), started)
	}
	if h.sends() != 0 || len(h.fh.restartNotices) != 0 || open() != 0 {
		t.Fatalf("backlog: sends=%d notices=%d still open=%d", h.sends(), len(h.fh.restartNotices), open())
	}
	settled := len(h.fs.finishStates)
	clear(h.fs.finishStates)
	h.sweepTwice(t, started)
	if settled != turnResumeBatch+10 || len(h.fs.finishStates) != 0 {
		t.Fatalf("settled %d turns, then %d again", settled, len(h.fs.finishStates))
	}
}
