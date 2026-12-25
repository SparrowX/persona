package claude

import (
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// BgStatuses maps a claude's sessions/<pid>.json status to the node's status.
// waiting is a question or dialog of its own, answered on the computer. shell
// (Claude Code 2.1.31x and later) is a turn that ended while a background
// command or Monitor still runs, which older builds wrote as idle; the commands
// come from the transcript (#6363). Anything else is unknown.
var BgStatuses = map[string]string{
	"busy": proto.StatusWorking, "idle": proto.StatusIdle, "shell": proto.StatusIdle, "waiting": proto.StatusBlocked,
}

// MapBgStatus classifies one raw sessions-file status; "" for an unknown value.
func MapBgStatus(raw string) string { return BgStatuses[raw] }

// OnAgentsList projects a parked session's pane on the agents list as idle:
// the state herdr reads off the title is not its own.
func OnAgentsList(a host.Agent) host.Agent {
	a.AgentStatus = proto.StatusIdle
	return a
}

// ParkedJobShownIn reports the session id of the background job whose pane
// currently shows agent a's title, or "" when the parked session's pane is not
// showing it. validID is the node's session-id validity verdict and is consulted
// only once the id is non-empty, matching the node's short-circuit.
func ParkedJobShownIn(sessionID, name, title string, validID func(string) bool) string {
	if sessionID == "" || !validID(sessionID) || name == "" || title != name {
		return ""
	}
	return sessionID
}
