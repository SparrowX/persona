package hub

import (
	"context"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/hub/updateprogram"
)

// The node-update relay route, its full-credential gate, request validation and response mapping
// live in hub/updateprogram behind NodeUpdateDeps. The root keeps machine resolution, the manager
// caller marker and the node RPC error mapping; the forward methods below are the white-box seams
// node_update_relay_test.go calls directly.

func (h *Hub) nodeUpdateRelayRoutes(api *http.ServeMux) {
	updateprogram.RegisterNodeUpdateRoutes(api, h.nodeUpdateDeps())
}

func (h *Hub) nodeUpdateRelay(w http.ResponseWriter, r *http.Request) {
	updateprogram.NodeUpdateRelay(w, r, h.nodeUpdateDeps())
}

func (h *Hub) nodeUpdateDeps() updateprogram.NodeUpdateDeps {
	return updateprogram.NodeUpdateDeps{
		FullCredentials: func(r *http.Request) bool {
			return principalOf(r.Context()).Role == roleFull
		},
		MachineOwner: h.machineOwner,
		MachineCall: func(mid, managerID string) (updateprogram.NodeUpdateCall, bool) {
			m := h.localMachine(mid)
			if m == nil {
				return nil, false
			}
			return func(ctx context.Context, method string, params any, out any) error {
				return m.call(withCaller(ctx, managerID), method, params, out)
			}, true
		},
		CallError: callErr,
	}
}

// nodeUpdateRelayLimit is the white-box seam TestNodeUpdateRelayWaitsForCommit calls; the limit
// itself lives with the relay in hub/updateprogram.
func nodeUpdateRelayLimit(method string) time.Duration {
	return updateprogram.NodeUpdateRelayLimit(method)
}

// nodeExecutableAbs is the white-box seam TestNodeExecutableAbs calls; target-OS path validation
// lives with the relay in hub/updateprogram.
func nodeExecutableAbs(targetOS, executable string) bool {
	return updateprogram.NodeExecutableAbs(targetOS, executable)
}
