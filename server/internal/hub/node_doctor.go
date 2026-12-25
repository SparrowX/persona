package hub

import (
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
)

// nodeDoctorRoutes mount the node self-check report and its fix in httpauth at the same point in
// registerAPIRoutes as before. The route semantics (#2429) live with the handlers in
// hub/httpauth/node_doctor_routes.go; the root keeps machine resolution and the node RPC.

func (h *Hub) nodeDoctorRoutes(api *http.ServeMux) {
	httpauth.RegisterNodeDoctorRoutes(api, h.machineOpsDeps())
}

// nodeDoctor is the white-box seam node_doctor_test.go calls; the full-device gate, locale params
// and response orchestration live in httpauth.NodeDoctor.
func (h *Hub) nodeDoctor(method string, timeout time.Duration) http.HandlerFunc {
	return h.withMachine(func(w http.ResponseWriter, r *http.Request, m *Machine) {
		httpauth.MachineNodeDoctor(w, r, h.machineOpsDeps(), h.machineNodeCall(m), method, timeout)
	})
}
