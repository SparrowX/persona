package hub

import (
	"net/http"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
)

// Machine user services (systemd/launchd) and Docker container management (#12353). The HTTP mechanics (route
// registration, query/body validation, typed records, response orchestration and node error mapping) live in
// hub/httpauth behind MachineOpsDeps; the root keeps machine resolution and the node RPC. All routes require a
// full device credential; answer-only devices and extension tokens are refused before the node is contacted.

func (h *Hub) machineServicesRoutes(api *http.ServeMux) {
	httpauth.RegisterMachineServiceRoutes(api, h.machineOpsDeps())
}

// machineServicesList is the white-box seam machine_services_test.go calls through withMachine.
func (h *Hub) machineServicesList(w http.ResponseWriter, r *http.Request) {
	h.withMachine(func(w http.ResponseWriter, r *http.Request, m *Machine) {
		httpauth.MachineServicesList(w, r, h.machineOpsDeps(), h.machineNodeCall(m))
	})(w, r)
}

// machineServicesLogs is the white-box seam machine_services_test.go calls through withMachine.
func (h *Hub) machineServicesLogs(w http.ResponseWriter, r *http.Request) {
	h.withMachine(func(w http.ResponseWriter, r *http.Request, m *Machine) {
		httpauth.MachineServicesLogs(w, r, h.machineOpsDeps(), h.machineNodeCall(m))
	})(w, r)
}

// machineServicesAction is the white-box seam machine_services_test.go calls through withMachine.
func (h *Hub) machineServicesAction(w http.ResponseWriter, r *http.Request) {
	h.withMachine(func(w http.ResponseWriter, r *http.Request, m *Machine) {
		httpauth.MachineServicesAction(w, r, h.machineOpsDeps(), h.machineNodeCall(m))
	})(w, r)
}

// handleServiceRPCErr is the white-box seam machine_services_test.go calls; the mapping lives in httpauth.
func handleServiceRPCErr(w http.ResponseWriter) func(error) bool {
	return httpauth.ServiceRPCErrorHandler(w)
}
