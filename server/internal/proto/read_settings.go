package proto

import "github.com/nwverse/persona/server/internal/wireids"

// Manual mark as read (#7356, docs/protocol/agent-states.md "Seen"): the hub's switch and its answers.

// ReadSettingsEventType is the message every app gets when the switch is turned on or off.
const ReadSettingsEventType HubEventType = "read_settings"

// ReadSettingsEvent is {"type":"read_settings","manual":bool}.
type ReadSettingsEvent struct {
	Manual bool         `json:"manual"`
	Type   HubEventType `json:"type"`
}

// NewReadSettingsEvent is the read_settings message for the switch now.
func NewReadSettingsEvent(manual bool) ReadSettingsEvent {
	return ReadSettingsEvent{Manual: manual, Type: ReadSettingsEventType}
}

func (ReadSettingsEvent) HubEventType() HubEventType { return ReadSettingsEventType }

// ReadSettingsResponse answers GET / PUT /api/v1/read-settings: the switch, and whether this device may change it.
type ReadSettingsResponse struct {
	CanWrite bool `json:"can_write"`
	Manual   bool `json:"manual"`
}

// SeenResponse answers POST /api/v1/sessions/{mid}/{sid}/seen when the hub keeps an automatic seen back while Manual
// mark as read is on: Recorded false.
type SeenResponse struct {
	OK       bool `json:"ok"`
	Recorded bool `json:"recorded"`
}

// RuntimeSeen identifies the observed result in a session.seen call. The runtime opts into turn-scoped
// receipts by supplying RuntimeReadTurn on its session row. An older runtime receives only the session id.
type RuntimeSeen struct {
	SessionID wireids.SessionID `json:"session_id"`
	Turn      string            `json:"runtime_read_turn,omitempty"`
}

// NewRuntimeSeen binds a receipt to the row the manager observed.
func NewRuntimeSeen(session, turn string) RuntimeSeen {
	return RuntimeSeen{SessionID: wireids.SessionID(session), Turn: turn}
}
