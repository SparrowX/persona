package node

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/identity"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
)

// readOutsideCall: a PermissionRequest of assistant conversation in.SessionID to read outside its own directory that
// it may make without a card (nodeassistant.ReadOutsideAllowed). Not for a guest's conversation or the Inbox's (what
// strangers sent keeps its confirmations).
func (n *Node) readOutsideCall(in hookInput) bool {
	path := nodeassistant.WorkspaceToolPath(in.ToolName, json.RawMessage(in.ToolInput))
	isGuest, _, _, _, _ := n.guestSessionInfo(string(in.SessionID), in.Cwd)
	if path == "" || isGuest {
		return false
	}
	origin, cwd := n.assistantOriginCwd(string(in.SessionID))
	if cwd == "" {
		cwd = n.assistantHome(string(in.SessionID), "")
	}
	if origin == originInbox {
		return false
	}
	return nodeassistant.ReadOutsideAllowed(in.ToolName, path, cwd, n.home, []string{n.dir, identity.DataDir(n.home)})
}
