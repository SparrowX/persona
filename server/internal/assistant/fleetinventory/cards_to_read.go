package fleetinventory

import "github.com/nwverse/persona/server/internal/proto"

// CardsToRead tells, of the sessions with pending cards, which have none but cards another app takes the answer to
// (proto.Interaction.AnsweredElsewhere).
type CardsToRead map[string]bool

// Add counts ix, a pending card.
func (c CardsToRead) Add(ix proto.Interaction) {
	only, counted := c[ix.SessionID]
	c[ix.SessionID] = ix.AnsweredElsewhere() && (only || !counted)
}

// Lock says on s's row, when it has only such cards, that they cannot be answered here (capabilities.approve): what the
// apps that do not know a card to read go by. The capabilities may be another row's too, so s gets its own.
func (c CardsToRead) Lock(s *proto.Session) {
	if !c[s.SessionID] || s.Capabilities == nil || !s.Capabilities.Approve {
		return
	}
	own := *s.Capabilities
	own.Approve = false
	s.Capabilities = &own
}
