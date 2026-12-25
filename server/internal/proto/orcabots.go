package proto

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/wireids"
)

// Orca bots (docs/integrations/orca.md "Bots found on a computer", #16891): the bots of the Orca app on one
// computer, as that computer's node reads them from Orca's local runtime socket (bots.roster, bots.chats,
// bots.items.list) and answers the manager's agentbot.roster and agentbot.items. Nothing here goes through Orca
// Cloud. Orca's own words (an item's status, a reply's label) are kept as Orca wrote them.

// OrcaRef is an identifier Orca gives one of its own things: a bot, a chat (an Orca structured session) or an item. It
// is opaque to Persona and never a Persona session or machine id: the Persona session of a chat is the Claude session
// its node lists it under.
type OrcaRef string

// OrcaBotRoster is what agentbot.roster answers: the bots of the computer's Orca. Running is false when Orca is not
// running there (no bots then, and nothing failed).
type OrcaBotRoster struct {
	Running bool      `json:"running"`
	Bots    []OrcaBot `json:"bots"`
}

// OrcaBot is one bot. BotID is Orca's id for it, the same for the bot's whole life (a new Home Chat keeps it).
// HomeSessionID is the Orca session of its open Home Chat, empty while it has none; every read and send of the bot
// resolves it again, so a bot that started a new Home Chat is followed there (bots.chats). Folder is the bot's home
// folder on the computer (where its Home Chat runs), empty while that chat is not listed. NeedsYou and Open count its
// items waiting on the owner and still open. An older node leaves out what follows Open.
type OrcaBot struct {
	BotID         OrcaRef `json:"bot_id"`
	Name          string  `json:"name"`
	Agent         string  `json:"agent,omitempty"`
	Paused        bool    `json:"paused,omitempty"`
	Specialty     string  `json:"specialty,omitempty"`
	HomeSessionID OrcaRef `json:"home_session_id,omitempty"`
	HomeTitle     string  `json:"home_title,omitempty"`
	LastActiveMs  int64   `json:"last_active_ms,omitempty"`
	Folder        string  `json:"folder,omitempty"`
	NeedsYou      int     `json:"needs_you,omitempty"`
	Open          int     `json:"open,omitempty"`
	// SessionID is the Persona session the computer lists the open Home Chat under; empty while no list has it.
	SessionID wireids.SessionID `json:"session_id,omitempty"`
	// AgentLabel names an Agent the apps do not know, as on the session's row (Session.agent_label).
	AgentLabel string `json:"agent_label,omitempty"`
	// State is what the bot's chats are doing: OrcaBotStateBlocked while one waits for an approval or an answer, else
	// OrcaBotStateWorking while one works, else OrcaBotStateIdle; OrcaBotStateUnknown ("", omitted on the wire) when
	// none of them is listed or an older node omits it.
	State OrcaBotState `json:"state,omitempty"`
	// LastSaid is the Home Chat's newest reply with words in it and Ask the newest question waiting on the owner, both as
	// Orca has them: cut short, with their Markdown.
	LastSaid string `json:"last_said,omitempty"`
	Ask      string `json:"ask,omitempty"`
}

// EventOrcaBotsChanged (node → manager, no params) says that what the computer's agentbot.roster answers changed, so
// the manager reads it now instead of at its next look. An older manager and hub ignore it.
const EventOrcaBotsChanged = "agentbot.changed"

// OrcaBotState is what a bot's chats are doing on its computer (OrcaBot.State): a closed set, with OrcaBotStateUnknown
// ("", omitted on the wire) when none of them is listed or an older node omits it. A value this build does not know
// (from a newer node) decodes as OrcaBotStateUnknown.
type OrcaBotState string

// The four values OrcaBot.State carries on the wire: nothing known, idle, working or blocked.
const (
	OrcaBotStateUnknown OrcaBotState = ""
	OrcaBotStateIdle    OrcaBotState = "idle"
	OrcaBotStateWorking OrcaBotState = "working"
	OrcaBotStateBlocked OrcaBotState = "blocked"
)

// Valid reports whether s is one of the four OrcaBotState values (OrcaBotStateUnknown included).
func (s OrcaBotState) Valid() bool {
	switch s {
	case OrcaBotStateUnknown, OrcaBotStateIdle, OrcaBotStateWorking, OrcaBotStateBlocked:
		return true
	}
	return false
}

// UnmarshalJSON decodes a wire state, collapsing any value this build does not know to OrcaBotStateUnknown.
func (s *OrcaBotState) UnmarshalJSON(b []byte) error {
	var raw string
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}
	if v := OrcaBotState(raw); v.Valid() {
		*s = v
	} else {
		*s = OrcaBotStateUnknown
	}
	return nil
}

// BotStatus is what a bot is doing, as its Agents → Bots row says it: a closed set the manager decides, never a client.
type BotStatus string

// The bots' statuses, the first that holds: its computer or its Orca cannot be reached, or it has no chat open; it waits
// on the owner; one of its chats works; it is paused; none of these.
const (
	BotUnavailable BotStatus = "unavailable"
	BotNeedsYou    BotStatus = "needs_you"
	BotWorking     BotStatus = "working"
	BotPaused      BotStatus = "paused"
	BotIdle        BotStatus = "idle"
)

// SessionBot is the `bot` of a personal Agent's row whose source is an Orca bot (docs/protocol/protocol.md "Personal
// Agent source status"), in that API's camelCase. SessionID is the Persona session of its open Home Chat on MachineID,
// which a client opens as any Agent's; left out while no list has it. Purpose and Ask are one plain line each.
type SessionBot struct {
	MachineID   wireids.MachineID `json:"machineId"`
	MachineName string            `json:"machineName,omitempty"`
	SessionID   wireids.SessionID `json:"sessionId,omitempty"`
	Agent       string            `json:"agent"`
	AgentLabel  string            `json:"agentLabel,omitempty"`
	Purpose     string            `json:"purpose,omitempty"`
	Status      BotStatus         `json:"status"`
	NeedsYou    int               `json:"needsYou"`
	OpenItems   int               `json:"openItems"`
	Ask         string            `json:"ask,omitempty"`
}

// OrcaBotItems is what agentbot.items answers: one bot's open items, newest activity first. Open counts all of them,
// also those the page or the statuses asked for leave out.
type OrcaBotItems struct {
	BotID OrcaRef       `json:"bot_id"`
	Name  string        `json:"name"`
	Items []OrcaBotItem `json:"items"`
	Open  int           `json:"open,omitempty"`
}

// OrcaItemStatus is an item's status in Orca's words. Waiting waits on something outside the bot and its owner;
// needs_you waits on the owner. A status this side does not know keeps its raw string and is not Valid.
type OrcaItemStatus string

// Orca's item statuses (Orca's BOT_ITEM_STATUSES).
const (
	OrcaItemPlanned  OrcaItemStatus = "planned"
	OrcaItemWorking  OrcaItemStatus = "working"
	OrcaItemWaiting  OrcaItemStatus = "waiting"
	OrcaItemNeedsYou OrcaItemStatus = "needs_you"
	OrcaItemDone     OrcaItemStatus = "done"
	OrcaItemCanceled OrcaItemStatus = "canceled"
)

// Valid reports whether s is one of Orca's item statuses.
func (s OrcaItemStatus) Valid() bool {
	switch s {
	case OrcaItemPlanned, OrcaItemWorking, OrcaItemWaiting, OrcaItemNeedsYou, OrcaItemDone, OrcaItemCanceled:
		return true
	}
	return false
}

// OrcaBotItem is one item: what the bot keeps track of for its owner. ChatSessionID is the Orca session of the chat it
// was raised in. Question is the bot's open question to the owner, set while the item needs them.
type OrcaBotItem struct {
	ItemID        OrcaRef           `json:"item_id"`
	Number        int               `json:"number,omitempty"`
	Title         string            `json:"title"`
	DoneMeans     string            `json:"done_means,omitempty"`
	Status        OrcaItemStatus    `json:"status"`
	ChatSessionID OrcaRef           `json:"chat_session_id,omitempty"`
	ChatTitle     string            `json:"chat_title,omitempty"`
	LastActiveMs  int64             `json:"last_active_ms,omitempty"`
	Question      *OrcaItemQuestion `json:"question,omitempty"`
	// SnoozedUntilMs is until when its owner put it off; 0 when they did not.
	SnoozedUntilMs int64 `json:"snoozed_until_ms,omitempty"`
}

// OrcaItemQuestion is a bot's question on an item: its event (EventID, what an answer names), a one-line Gist, the
// whole Text (Markdown) and the decisions it offers quick replies for. An answer to a single decision is the reply's
// label; with several, one line per decision, "<question line> → <label>" (Orca's own format).
type OrcaItemQuestion struct {
	EventID   OrcaRef            `json:"event_id"`
	Gist      string             `json:"gist,omitempty"`
	Text      string             `json:"text,omitempty"`
	Decisions []OrcaItemDecision `json:"decisions,omitempty"`
}

// OrcaItemDecision is one question of an ask with its quick replies; Multi when several may be picked.
type OrcaItemDecision struct {
	Question string          `json:"question"`
	Multi    bool            `json:"multi,omitempty"`
	Replies  []OrcaItemReply `json:"replies"`
}

// OrcaItemReply is one quick reply: its label (what answering with it posts), what it means, and whether the bot
// recommends it.
type OrcaItemReply struct {
	Label       string `json:"label"`
	Detail      string `json:"detail,omitempty"`
	Recommended bool   `json:"recommended,omitempty"`
}
