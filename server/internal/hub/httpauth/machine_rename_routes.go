package httpauth

import (
	"net/http"

	"github.com/nwverse/persona/server/internal/i18n"
)

// PUT /api/v1/machines/{id}/name: a signed-in full device renames a computer from the apps' machine details.
// The hub keeps the rename state machine (renameMachine) behind MachineDeps; registration, request decoding,
// the typed response and error mapping live here.

type machineRenameRequest struct {
	Name string `json:"name"`
}

type machineRenameResponse struct {
	OK   bool   `json:"ok"`
	Name string `json:"name"`
}

// RegisterMachineRenameRoute mounts the device rename route on the protected app api mux, at the same point in
// registerAPIRoutes as the old h.machineRenameRoutes registrar.
func RegisterMachineRenameRoute(mux *http.ServeMux, d MachineDeps) {
	mux.HandleFunc("PUT /api/v1/machines/{id}/name", func(w http.ResponseWriter, r *http.Request) {
		who := d.DeviceCaller(r)
		if !who.Full {
			writeErrCode(w, http.StatusForbidden, "forbidden", i18n.Err("hub-machine_rename.forbidden"))
			return
		}
		var in machineRenameRequest
		if err := decodeJSONBody(w, r, &in, 4<<10); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		name, err := d.RenameMachine(r.Context(), r.PathValue("id"), in.Name, who.Actor, "device")
		if err != nil {
			d.WriteAddErr(w, err)
			return
		}
		writeJSON(w, machineRenameResponse{OK: true, Name: name})
	})
}
