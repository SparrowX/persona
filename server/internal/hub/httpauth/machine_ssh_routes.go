package httpauth

import (
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
)

// The app-API SSH setup routes: POST /api/v1/machines/ssh/test and POST /api/v1/machines/ssh. The hub keeps the
// probe/add core (probeMachineSSH, addSSHMachine) behind MachineDeps; this file owns registration, the bearer/source
// and browser-write gate, request decoding, the typed response and error mapping.

type sshAddRequest struct {
	SSHHost string `json:"ssh_host"`
	Name    string `json:"name"`
	ID      string `json:"id"`
}

type sshAddResponse struct {
	Machine string `json:"machine"`
}

// RegisterMachineSSHRoutes mounts the SSH probe and add routes on the protected app api mux, at the same point in
// registerAPIRoutes as the old h.machineSSHRoutes registrar.
func RegisterMachineSSHRoutes(mux *http.ServeMux, d MachineDeps) {
	mux.HandleFunc("POST /api/v1/machines/ssh/test", func(w http.ResponseWriter, r *http.Request) {
		who, ok := sshSetupDevice(d, w, r)
		if ok {
			d.TestSSH(w, r, who.Actor)
		}
	})
	mux.HandleFunc("POST /api/v1/machines/ssh", func(w http.ResponseWriter, r *http.Request) {
		who, ok := sshSetupDevice(d, w, r)
		if !ok {
			return
		}
		var in sshAddRequest
		if err := decodeJSONBody(w, r, &in, 4<<10); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		id, err := d.AddSSHMachine(r.Context(), &MachineConfigView{
			Kind: KindSSH, SSHHost: in.SSHHost, Name: in.Name, ID: in.ID,
		}, who.Actor)
		if err != nil {
			d.WriteAddErr(w, err)
			return
		}
		writeJSON(w, sshAddResponse{Machine: id})
	})
}

// Unlike the admin cookie session, the app must present a bearer explicitly. Do not accept a URL credential for
// this action, and reject cross-origin browser writes. The master token is usable only over loopback.
func sshSetupDevice(d MachineDeps, w http.ResponseWriter, r *http.Request) (DeviceCaller, bool) {
	who := d.DeviceCaller(r)
	auth := r.Header.Get("Authorization")
	if !who.Full || (who.Master && !d.SourceLoopback(r)) ||
		!strings.HasPrefix(auth, "Bearer ") || auth == "Bearer " {
		writeErrCode(w, http.StatusForbidden, "forbidden", i18n.Err("hub-machines_ssh.device_forbidden"))
		return who, false
	}
	if code, err := WriteCheck(r, false); err != nil {
		writeErrCode(w, http.StatusForbidden, code, err)
		return who, false
	}
	return who, true
}
