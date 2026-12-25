package cardanswer

import (
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// An answer to a card to read is refused with where to give it: in Orca for a card Orca alone takes the answer to, in
// the agent's own terminal for any other.
func TestReadOnlySaysWhereToAnswer(t *testing.T) {
	for _, tc := range []struct {
		ix   proto.Interaction
		want string
	}{
		{proto.Interaction{Kind: proto.IxPermission, TerminalOnly: true, AnswerIn: proto.AnswerAppOrca}, "card-answer_in.orca"},
		{proto.Interaction{Kind: proto.IxQuestion, TerminalOnly: true}, "assistant-codex_delivery.terminal_only"},
		{proto.Interaction{Kind: proto.IxScreen, TerminalOnly: true}, "assistant-codex_delivery.terminal_review"},
	} {
		err := ReadOnly(tc.ix)
		if want := i18n.T(i18n.Default, tc.want); err.Error() != want || !IsReadOnly(err) {
			t.Errorf("%s in %q: %v, want %q", tc.ix.Kind, tc.ix.AnswerIn, err, want)
		}
	}
	if IsReadOnly(errors.New("something else")) {
		t.Error("any error reads as a card to read")
	}
}
