package assistantwire

import "encoding/json"

// PersonaSettingsID is the remove target identifier the hub's own settings route accepts.
type PersonaSettingsID string

// PersonaSettingsInput is the complete built-in persona_settings tool call, shared by direct and
// exact-batch execution. It is a wire/contract shape so the assistant root and settings component
// can share it without either declaring an application record.
type PersonaSettingsInput struct {
	Action string            `json:"action"`
	Key    string            `json:"key"`
	Value  json.RawMessage   `json:"value"`
	ID     PersonaSettingsID `json:"id"` // remove's, as the hub's own settings take it
	// Reason and UserQuote are what the approval card shows besides the change (settingcard): why the
	// assistant asks, and the owner's own words that asked for it. Optional; never the setting's value.
	Reason    string `json:"reason,omitempty"`
	UserQuote string `json:"user_quote,omitempty"`
}
