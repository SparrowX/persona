package node

import (
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/proto"
)

// boundQuietAgyAssistantsIn drops from rows the Antigravity assistant conversations that are quiet (a compaction in
// flight is not: the row shows its status from before it), not kept, and older than offlineWindow or past the newest
// maxAssistantOffline quiet ones; every other row stays, in its order. Uses the list pass's path resolutions and
// guest-directory memo (nil for fresh checks).
func (n *Node) boundQuietAgyAssistantsIn(rows []proto.Session, now time.Time, pass *codexListPass) []proto.Session {
	kept := n.keptSessions()
	return agy.BoundQuietAssistants(rows, now, agyAgent, offlineWindow, maxAssistantOffline, func(s *proto.Session) bool {
		return !kept[s.SessionID] && n.runtimes.activeCompaction(s.SessionID) == nil && n.runtimeAssistantIn(s.SessionID, pass)
	}, n.agySwarmWorks)
}
