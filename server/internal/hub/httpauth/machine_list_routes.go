package httpauth

import (
	"net/http"
	"slices"

	"github.com/nwverse/persona/server/internal/proto"
)

// GET /api/v1/machines: the machines the apps see, in the manager report order with hub.json
// entries another computer absorbed still reaching them. An extension token sees only its own
// manager's machines. The root builds the fleet projection and owns the extension ownership
// lookup; this file owns the extension filter, localization and the typed response record.

type machineListResponse struct {
	Machines []proto.Machine `json:"machines"`
}

// RegisterMachineListRoute mounts the app machine list on the protected app api mux, at the same
// point in registerAPIRoutes as the old h.machineRoutes registrar.
func RegisterMachineListRoute(mux *http.ServeMux, d MachineOpsDeps) {
	mux.HandleFunc("GET /api/v1/machines", func(w http.ResponseWriter, r *http.Request) {
		list := d.MachineList()
		if em := d.ExtensionManager(r); em != "" {
			list = slices.DeleteFunc(list, func(m proto.Machine) bool { return d.MachineOwner(m.ID) != em })
		}
		writeJSON(w, machineListResponse{Machines: d.LocalizedMachines(d.RequestLang(r), list)})
	})
}
