package runtimeextras

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// SendHeld is Send and then GiveBack, for a test that waits for both. A node does not: nothing waits for GiveBack there.
func SendHeld(conn context.Context, peer *rpc.Peer, session string, edit HeldEdit, send func(context.Context, assistantwire.RewindHeld) error) error {
	return errors.Join(edit.Send(conn, peer, session, send), edit.GiveBack(conn, peer, session))
}
