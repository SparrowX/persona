package fleetinventory

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// A session's row says its cards cannot be answered here while all of them are another app's to take, in whichever
// order they came; one card the owner can answer here keeps it open. Rows that share capabilities keep theirs.
func TestCardsToReadLockTheRow(t *testing.T) {
	read := proto.Interaction{TerminalOnly: true, AnswerIn: proto.AnswerAppOrca}
	codex := proto.Interaction{TerminalOnly: true}
	for _, tc := range []struct {
		name   string
		cards  []proto.Interaction
		locked bool
	}{
		{"none", nil, false},
		{"one to read", []proto.Interaction{read}, true},
		{"two to read", []proto.Interaction{read, read}, true},
		{"then one to answer", []proto.Interaction{read, {}}, false},
		{"after one to answer", []proto.Interaction{{}, read, read}, false},
		{"one its own terminal takes", []proto.Interaction{codex}, false},
	} {
		cards := CardsToRead{}
		for _, ix := range tc.cards {
			ix.SessionID = "s"
			cards.Add(ix)
		}
		shared := &proto.SessionCapabilities{Read: true, Send: true, Interrupt: true, Approve: true}
		row, other, plain := proto.Session{SessionID: "s", Capabilities: shared}, proto.Session{SessionID: "o", Capabilities: shared}, proto.Session{SessionID: "s"}
		cards.Lock(&row)
		cards.Lock(&other)
		cards.Lock(&plain)
		if row.Capabilities.Approve == tc.locked || !row.Capabilities.Send || !row.Capabilities.Interrupt || !other.Capabilities.Approve || plain.Capabilities != nil {
			t.Errorf("%s: %+v, another row %+v, one without capabilities %v", tc.name, row.Capabilities, other.Capabilities, plain.Capabilities)
		}
	}
}
