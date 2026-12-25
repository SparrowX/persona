package archiveread

import "github.com/nwverse/persona/server/internal/proto"

// EndedOnItsOwn: c, an Agent Persona started that was running, stopped because it quit (told to or by itself), not
// because the user stopped it, it was idle or a restart cut it off; and nothing in it is still going on.
func EndedOnItsOwn(c proto.Session) bool {
	switch {
	case c.Assistant, c.SourceKind != "", !c.StartedByPersona, c.Starting:
		return false
	case c.Status != proto.StatusOffline || c.PaneID != "" || c.Capabilities == nil:
		return false
	case c.PendingInteractions > 0 || CloseBusy(c):
		return false
	}
	switch c.Agent {
	case "", "claude", "codex", "traex":
	default:
		return false
	}
	switch c.Capabilities.StopCause {
	case proto.StopUnknown, proto.StopExit:
		return true
	}
	return false
}
