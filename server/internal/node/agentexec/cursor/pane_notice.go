package cursor

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// UnlinkedPaneHistory is the synthetic history cursor for a pane whose transcript cannot be linked yet.
func UnlinkedPaneHistory(agentKey, sessionID string) string {
	return agentKey + "-pane:" + sessionID
}

// UnlinkedPaneItems builds the placeholder notice shown for such a pane. A request that asks for user inputs only
// gets an empty page rather than the system notice.
func UnlinkedPaneItems(agentKey, notice string, now time.Time, userInputs bool) []proto.Item {
	if userInputs {
		return []proto.Item{}
	}
	return []proto.Item{{ID: agentKey + "#0", Seq: 1, Role: "system", Kind: "notice", Text: notice, TS: now.UTC()}}
}
