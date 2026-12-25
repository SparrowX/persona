package larkxdm

import (
	"context"
)

// BoolPolicy is a nil-safe owner setting reader.
func BoolPolicy(value *bool) func(context.Context) bool {
	return func(context.Context) bool { return value != nil && *value }
}

// BoolOn reports a nil-safe boolean setting.
func BoolOn(value *bool) bool { return value != nil && *value }

// FullStartVisitor returns the visitor origin fields for a full DM start.
func FullStartVisitor(enabled bool, id string) (bool, string) {
	if enabled {
		return false, ""
	}
	return true, id
}

// SettingChangeKey is the localization key for the owner setting change card.
const SettingChangeKey = "assistant-settings_tool.change_larkx_guest_full_session_unrestricted"

// PolicyFrom returns a context-independent policy for a settings snapshot.
func PolicyFrom(value *bool) func(context.Context) bool { return BoolPolicy(value) }
