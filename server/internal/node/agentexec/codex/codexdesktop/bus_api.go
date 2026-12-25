package codexdesktop

import (
	"context"
	"net"
)

// Bus is the node-facing handle to one Codex desktop IPC connection. It is the
// same length-framed JSON protocol client the Driver uses; the node root keeps
// its platform dial/socket seams and the user-facing not-loaded refusal.
type Bus = codexDesktop

// BusFrame is one JSON bus frame.
type BusFrame = codexDesktopFrame

// NewBus wraps an established bus connection, applies the caller deadline and
// completes the initialize handshake. The connection is closed on a failed
// handshake; on success the caller owns it through Bus.Close.
func NewBus(ctx context.Context, conn net.Conn) (*Bus, error) {
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	c := &codexDesktop{conn: conn}
	if _, err := c.request("initialize", codexInitializeParams{ClientType: codexAssistantClient}, ""); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return c, nil
}

// Close closes the bus connection.
func (c *Bus) Close() error { return c.conn.Close() }

// OwnerDiscovery asks the bus which window owns the given conversation.
func (c *Bus) OwnerDiscovery(thread string) (BusFrame, error) {
	return c.request("thread-owner-discovery", codexOwnerDiscoveryParams{HostID: "local", ConversationID: thread}, "")
}
