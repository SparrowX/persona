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
	inspection = !ix.OutwardWrite && ix.GatedCommand == nil && readonlycmd.SafeCardWithExternal(ix.ToolInput, ix.Cwd, loopProven, external)
	return inspection && readProven, inspection && !readProven, inspection && !readProven
}
