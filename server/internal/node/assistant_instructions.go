package node

import nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"

// instructionsStale is the assistantProc-bound adapter for the moved pure
// predicate; the process state stays in the node root.
func (p *assistantProc) instructionsStale() bool {
	return nodeassistant.InstructionsStale(p.agent, p.cwd, p.instructions, p.noAskSkills, p.noAsk)
}
