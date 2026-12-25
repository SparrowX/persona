package hub

import (
	"net/http"
	"net/netip"
	"slices"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
)

// Container-gateway parsing lives in hub/httpauth/admin_gateway.go. The root keeps the h.admin.gateways seam
// binding and the Hub method the ingress/gate call sites use. The old lowercase pure wrappers were zero-call
// after the fixture-free gateway test converged into httpauth (phase 2a, #34788).

func (h *Hub) adminGateway(ip netip.Addr) bool {
	if h.admin.gateways != nil {
		return slices.Contains(h.admin.gateways(), ip.Unmap().WithZone(""))
	}
	return httpauth.ContainerGateway(ip, nil)
}

// The network page, its route registration and the access/public edits live in
// hub/httpauth/admin_handlers_network.go. The machine network diagnostic route lives in
// hub/httpauth/machine_network_routes.go behind the MachineOpsDeps ports; the root keeps the
// generic slice helper other root files use and the thin withMachine/callNode seam below.

func nonNilSlice[T any](s []T) []T { return httpauth.NonNilSlice(s) }

type networkField = httpauth.NetworkField

func editNetworkSection(o *jsonObject, section string, fields []networkField) error {
	return httpauth.EditNetworkSection(o, section, fields)
}

// machineNetwork is the white-box seam machine_network_test.go calls; the gate, node call and
// response orchestration live in httpauth.MachineNetwork.
func (h *Hub) machineNetwork() http.HandlerFunc {
	return h.withMachine(func(w http.ResponseWriter, r *http.Request, m *Machine) {
		httpauth.MachineNetwork(w, r, h.machineOpsDeps(), h.machineNodeCall(m))
	})
}

func (h *Hub) machineNetworkRoutes(api *http.ServeMux) {
	httpauth.RegisterMachineNetworkRoutes(api, h.machineOpsDeps())
}
