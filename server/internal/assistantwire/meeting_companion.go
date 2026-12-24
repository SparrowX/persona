package assistantwire

import (
	"bytes"
	"fmt"
)

// PrivateAskMode is the closed channel enum for in-meeting private questions.
type PrivateAskMode string

// Private ask channel modes for in-meeting private questions.
const (
	PrivateAskModeUnset    PrivateAskMode = ""
	PrivateAskModeDirect   PrivateAskMode = "direct"
	PrivateAskModeMainChat PrivateAskMode = "main_chat"
	PrivateAskModeUnknown  PrivateAskMode = "unknown"
)

// Valid reports whether m is a recognized configured private-ask channel.
func (m PrivateAskMode) Valid() bool {
	return m == PrivateAskModeDirect || m == PrivateAskModeMainChat
}

// CompanionToggle is a closed tri-state boolean setting (unset, off, on) serialized as JSON true/false when set.
type CompanionToggle uint8

const (
	CompanionToggleUnset CompanionToggle = iota
	CompanionToggleOff
	CompanionToggleOn
)

// CompanionToggleOf encodes a concrete boolean as a set CompanionToggle.
func CompanionToggleOf(v bool) CompanionToggle {
	if v {
		return CompanionToggleOn
	}
	return CompanionToggleOff
}

// Valid reports whether t is a defined CompanionToggle state.
func (t CompanionToggle) Valid() bool {
	return t <= CompanionToggleOn
}

// IsZero reports whether the toggle is unset (used by json omitzero).
func (t CompanionToggle) IsZero() bool { return t == CompanionToggleUnset }

// Set reports whether an explicit true/false choice was stored.
func (t CompanionToggle) Set() bool { return t != CompanionToggleUnset }

// Bool reports whether the toggle is explicitly on.
func (t CompanionToggle) Bool() bool { return t == CompanionToggleOn }

// MarshalJSON encodes set values as JSON true/false and unset as null.
func (t CompanionToggle) MarshalJSON() ([]byte, error) {
	switch t {
	case CompanionToggleOn:
		return []byte("true"), nil
	case CompanionToggleOff:
		return []byte("false"), nil
	case CompanionToggleUnset:
		return []byte("null"), nil
	default:
		return nil, fmt.Errorf("invalid CompanionToggle %d", t)
	}
}

// UnmarshalJSON decodes JSON true/false/null into the closed tri-state toggle.
func (t *CompanionToggle) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	switch {
	case bytes.Equal(trimmed, []byte("true")):
		*t = CompanionToggleOn
		return nil
	case bytes.Equal(trimmed, []byte("false")):
		*t = CompanionToggleOff
		return nil
	case bytes.Equal(trimmed, []byte("null")):
		*t = CompanionToggleUnset
		return nil
	default:
		return fmt.Errorf("invalid boolean toggle %q", string(trimmed))
	}
}

// MeetingCompanionSettings is the persisted configuration for real-time auto-explanations
// and in-meeting private questions. Embedded in assistant.Settings so JSON keys stay flat.
type MeetingCompanionSettings struct {
	MeetingLiveExplainer        CompanionToggle `json:"meeting_live_explainer,omitzero"`
	MeetingLiveExplainerContext *string         `json:"meeting_live_explainer_context,omitempty"`
	MeetingPrivateAskEnabled    CompanionToggle `json:"meeting_private_ask_enabled,omitzero"`
	MeetingPrivateAskMode       PrivateAskMode  `json:"meeting_private_ask_mode,omitempty"`
}

// MeetingCompanionView is the effective, non-pointer projection sent to clients.
type MeetingCompanionView struct {
	MeetingLiveExplainer        bool   `json:"meeting_live_explainer"`
	MeetingLiveExplainerContext string `json:"meeting_live_explainer_context"`
	MeetingPrivateAskEnabled    bool   `json:"meeting_private_ask_enabled"`
	MeetingPrivateAskMode       string `json:"meeting_private_ask_mode"`
}
