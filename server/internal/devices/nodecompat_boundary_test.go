package devices

import (
	"testing"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestNodeHasBoundaryConstraintsCapability(t *testing.T) {
	// Pre-handshake node (Protocol == 0) must never be assumed to enforce boundary_constraints.
	if nodeHas(proto.NodeInfo{Protocol: 0}, nodeproto.BoundaryConstraints) {
		t.Fatal("pre-handshake node must not claim boundary_constraints capability")
	}
	// Handshake node that omits the capability must fail closed.
	if nodeHas(proto.NodeInfo{Protocol: 1, Capabilities: []string{nodeproto.Sessions}}, nodeproto.BoundaryConstraints) {
		t.Fatal("legacy node lacking boundary_constraints capability must return false")
	}
	// Handshake node announcing boundary_constraints returns true.
	if !nodeHas(proto.NodeInfo{Protocol: 1, Capabilities: []string{nodeproto.Sessions, nodeproto.BoundaryConstraints}}, nodeproto.BoundaryConstraints) {
		t.Fatal("node announcing boundary_constraints capability must return true")
	}
}
