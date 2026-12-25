package node

import (
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func (n *Node) preparedMCPMounts(cwd string) assistantwire.AssistantMCPMounts {
	key := assistantPrepareDir(cwd)
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.assistantPrepared[key].mcpMounts
}
