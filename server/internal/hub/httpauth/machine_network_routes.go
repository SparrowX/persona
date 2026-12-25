package httpauth

import (
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/proto"
)

// Machine network diagnostics (the machine page's network card): the hub probes the node's
// network and proxy state with empty parameters, so query and body input can never become probe
// targets. The root keeps machine resolution and the node RPC; this file owns registration, the
// full-device gate and response orchestration. The 15s machineNetworkTimeout is shared with the
// network handler in admin_handlers_network.go.

// RegisterMachineNetworkRoutes mounts GET /api/v1/machines/{mid}/network on the protected app api
// mux, at the same point in registerAPIRoutes as the old h.machineNetworkRoutes registrar.
func RegisterMachineNetworkRoutes(mux *http.ServeMux, d MachineOpsDeps) {
	mux.HandleFunc("GET /api/v1/machines/{mid}/network", d.WithMachine(func(w http.ResponseWriter, r *http.Request, _ string, call MachineNodeCall) {
		MachineNetwork(w, r, d, call)
	}))
}

// MachineNetwork answers GET .../network for one resolved machine.
func MachineNetwork(w http.ResponseWriter, r *http.Request, d MachineOpsDeps, call MachineNodeCall) {
	if !d.FullDevice(r) {
		writeErr(w, http.StatusForbidden, errors.New("machine network diagnostics require a full device"))
		return
	}
	// The node always receives empty probe parameters, whatever the query or body carries.
	out, ok := call(w, r, proto.MethodMachineNetwork, proto.MachineNetworkParams{},
		machineNetworkTimeout, "", nil)
	if !ok {
		return
	}
	writeRawJSON(w, out)
}
