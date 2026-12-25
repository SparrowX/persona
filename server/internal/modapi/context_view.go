package modapi

import (
	"encoding/json"

	"github.com/nwverse/persona/sdk/go/wire"
)

// ContextViewMaxBytes is the maximum size of a validated read-only static ContextView (wire.ContextViewMost).
const ContextViewMaxBytes = wire.ContextViewMost

// ParseReadOnlyContextView validates a server-projected, static read-only ContextView and returns its trimmed
// JSON for storage and delivery. The narrow adapter keeps feature modules (task-workspace) on the SPI: they build
// literal display components and never import the wire package or enable actions, $expr bindings, model state,
// HTML or pages. It is the same validator the Assistant question evidence path uses.
func ParseReadOnlyContextView(raw []byte) (json.RawMessage, error) {
	_, trimmed, err := wire.ParseContextView(raw)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(trimmed), nil
}
