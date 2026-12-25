package hub

import (
	"net/http"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
)

// machineToolchainRoutes mounts the on-demand read-only development toolchain and environment
// profile route in httpauth at the same point in registerAPIRoutes as before. The root keeps
// machine resolution and the node RPC; the full-device gate, refresh parsing and response
// orchestration live in httpauth.

func (h *Hub) machineToolchainRoutes(api *http.ServeMux) {
	httpauth.RegisterMachineToolchainRoutes(api, h.machineOpsDeps())
}

// machineToolchain is the white-box seam machine_toolchain_test.go calls through withMachine.
func (h *Hub) machineToolchain(w http.ResponseWriter, r *http.Request) {
	h.withMachine(func(w http.ResponseWriter, r *http.Request, m *Machine) {
		httpauth.MachineToolchain(w, r, h.machineOpsDeps(), h.machineNodeCall(m))
	})(w, r)
}
