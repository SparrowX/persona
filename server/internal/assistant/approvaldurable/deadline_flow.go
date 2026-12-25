// Persona: layer application

package approvaldurable

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// NudgeDeadline returns the live effective deadline for a card the Lark sweep is
// about to nudge. A question pauses that deadline; completed pauses have already
// moved the published deadline by their cumulative duration. Reading the
// prepared interaction here also follows an implementation that extends its
// window. Verbatim move of the root approvalNudgeDeadline.
func (f ClarifyFlow) NudgeDeadline(p ClarifyPort, ix proto.Interaction) (time.Time, bool) {
	var (
		deadline time.Time
		ok       bool
	)
	p.WithFleet(func(tx FleetTx) {
		card := tx.CardByID(ix.ID)
		if card == nil {
			// The hub lookup immediately before this check is authoritative for an
			// ordinary interaction that has no process-local prepared approval.
			deadline, ok = ix.ExpiresAt, true
			return
		}
		if card.Claimed() || card.Resolution() != nil {
			return
		}
		a := card.Prepared()
		if a == nil {
			deadline, ok = card.IxPtr().ExpiresAt, true
			return
		}
		if a.Terminal || a.Paused {
			return
		}
		deadline, ok = card.IxPtr().ExpiresAt, true
	})
	return deadline, ok
}

// ChannelEnded resumes expiry after this Lark answer has either been delivered
// or its failure has been reported. Other overlapping answers keep their own
// entries and continue to hold the pause.
func (f ClarifyFlow) ChannelEnded(p ClarifyPort, id, runID string) {
	var (
		ix   proto.Interaction
		tell bool
	)
	p.WithFleet(func(tx FleetTx) {
		card := tx.CardByID(id)
		if card == nil || card.Prepared() == nil {
			return
		}
		delete(card.Prepared().ChannelRuns, runID)
		ix, tell = f.resume(p, tx, card)
	})
	if tell {
		p.ShowCard(ix)
	}
}
