package dispatchcap

import (
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/readonlycmd"
)

// BashInspectionWithNodeProof is BashInspection with the executing node's proof for this exact input.
// The hub still parses every segment; the proof only supplies the external classifier that SafeCard lacked.
func BashInspectionWithNodeProof(ix proto.Interaction, loopProven, readProven, externalProven bool) (inspection, ask, unconfirmed bool) {
	if bashCommand(ix.ToolInput) == "" {
		return false, true, false
	}
	var external readonlycmd.ExternalClassifier
	if externalProven {
		external = func(string, []string, string) (bool, bool) { return true, true }
	}
	// The node's readProven is the exact-input, filesystem-resolved proof for the
	// execution cwd and any validated literal cd chain. The hub still parses the
	// whole command; the proof only lets its lexical card scope propagate cd.
	// ExecutionCwd is the real shell cwd (possibly a subdirectory of ix.Cwd); an
	// empty value keeps the strict card-root base for older nodes.
	inspection = !ix.OutwardWrite && ix.GatedCommand == nil && readonlycmd.SafeCardWithNodeReadProof(ix.ToolInput, ix.Cwd, ix.ExecutionCwd, loopProven, external, readProven)
	return inspection && readProven, inspection && !readProven, inspection && !readProven
}
