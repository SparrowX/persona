package node

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
)

// An error Antigravity shows only on its screen (#26936): pure eligibility,
// screen parsing, retry, and step construction live in node/agentexec/agy
// (screenerror.go). This file wires Node's pane reader, conversation binding,
// and transcriptindex.AgyScreenErrorBook.

func (n *Node) agyReadScreenError(id, pane, conversation, status string, turn agyTurnEvidence, complete bool, now time.Time) bool {
	return agy.ReadScreenError(
		pane,
		conversation,
		status,
		turn,
		complete,
		now,
		&n.agyScreenErrs,
		func() bool { return n.agyConversation(id, pane) == conversation },
		func(ctx context.Context, p string, rows int) (string, error) {
			return n.readPane(ctx, p, "recent-unwrapped", rows)
		},
		func(err error) bool { return errors.Is(err, herdr.ErrTruncated) },
	)
}

func (n *Node) agyTurnScreenError(conversation string, turn agyTurnEvidence) (agyTurnEvidence, int64) {
	return n.agyScreenErrs.TurnWithScreenErrors(conversation, turn)
}
