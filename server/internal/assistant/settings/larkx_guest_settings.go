package settings

import "github.com/nwverse/persona/server/internal/assistantwire"

const LarkxGuestFullSessionUnrestrictedKey = "assistant.larkx_guest_full_session_unrestricted"

const LarkxGuestFullSessionUnrestrictedChangeKey = "assistant-settings_tool.change_larkx_guest_full_session_unrestricted"

func init() {
	CardTitleKeys[LarkxGuestFullSessionUnrestrictedKey] = "title_larkx_guest_full_session_unrestricted"
	managerCatalog()[LarkxGuestFullSessionUnrestrictedKey] = assistantwire.Setting{
		Title: "Run full Lark DM sessions with ordinary local permissions",
		About: "off (the default): full private-DM sessions keep visitor isolation and the curated Persona tool boundary. on: only sessions that already requested full session access without a workspace revision run as ordinary local Persona sessions; the Lark reply tool, allowlist, review cards and full-turn prompt remain. Narrow, read-only and workspace-revision guests remain isolated.",
		Value: "true or false (default false)",
	}
}
