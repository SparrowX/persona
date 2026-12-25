package cardanswer

import (
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/codexq"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// errInOrca refuses an answer to a card only Orca takes the answer to (proto.AnswerAppOrca).
var errInOrca = i18n.Err("card-answer_in.orca")

// ReadOnly is why ix, a card to read (proto.Interaction.TerminalOnly), takes no answer: where to give it instead.
func ReadOnly(ix proto.Interaction) error {
	switch {
	case ix.AnswerIn == proto.AnswerAppOrca:
		return errInOrca
	case ix.Kind == proto.IxScreen:
		return codexq.ErrTerminalReview
	}
	return codexq.ErrTerminalOnly
}

// IsReadOnly reports whether err is ReadOnly's: the route answers it with the code terminal_only.
func IsReadOnly(err error) bool {
	return errors.Is(err, errInOrca) || errors.Is(err, codexq.ErrTerminalReview) || errors.Is(err, codexq.ErrTerminalOnly)
}
