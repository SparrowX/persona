package hub

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/clientop/clientoptest"
	"github.com/nwverse/persona/server/internal/rpc"
)

func sendOnceProcess(t *testing.T, database *db.DB, send func(context.Context) error) (*rpc.Peer, func(map[string]any) error) {
	t.Helper()
	h := newTestHub(t)
	h.store = database
	return pipeNode(t, h, "box", send), func(params map[string]any) error {
		_, err := h.sendOnce(t.Context(), h.byID["box"], "session.send", params, "")
		return err
	}
}

// Persist production sendOnce outcomes across OS process exits, with a real
// database and a fake node. Unknown delivery must never become permission to send.
func TestSendOnceProcessRestart(t *testing.T) {
	clientoptest.CheckSendOnceProcessRestart(t, func(t *testing.T, database *db.DB, send func(context.Context) error) (*rpc.Peer, func(map[string]any) error) {
		return sendOnceProcess(t, database, send)
	})
}

func TestSendOnceProcessHelper(t *testing.T) {
	clientoptest.RunSendOnceProcess(t, func(t *testing.T, database *db.DB, send func(context.Context) error) (*rpc.Peer, func(map[string]any) error) {
		return sendOnceProcess(t, database, send)
	})
}
