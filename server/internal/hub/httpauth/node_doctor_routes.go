package httpauth

import (
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

// Node self-check (#2429): the machine page's "What this computer can do" card shows what
// `personad node doctor` finds on a computer (docs/server/machines.md "Doctor: what this computer can do").
// The report names paths and the commands of the user's own hooks, and the fix rewrites files on the computer,
// so both routes are for a full device alone; an answer-only device and the tokens an extension
// holds are refused before the node hears of it. GET only reads: the hub never sends fix to
// node.doctor, so a query string cannot ask for a write. The old node that does not know the method
// answers "unknown method", which the web turns into "Update node". The root keeps machine
// resolution and the node RPC; this file owns registration, the full-device gate, the locale params
// record and response orchestration.

const (
	nodeDoctorReportTimeout = 45 * time.Second
	nodeDoctorFixTimeout    = 60 * time.Second
)

// nodeDoctorParams is the node.doctor / node.doctor.fix request. Only an explicit Accept-Language
// opts into localized prose; an absent header omits the field, keeping the legacy empty params and
// zh-Hans report. In particular, the user language learned from another device must not change an
// old reader's response.
type nodeDoctorParams struct {
	Locale string `json:"locale,omitempty"`
}

// RegisterNodeDoctorRoutes mounts the self-check report and its fix on the protected app api mux,
// at the same point in registerAPIRoutes as the old h.nodeDoctorRoutes registrar.
func RegisterNodeDoctorRoutes(mux *http.ServeMux, d MachineOpsDeps) {
	mux.HandleFunc("GET /api/v1/machines/{mid}/doctor", d.WithMachine(func(w http.ResponseWriter, r *http.Request, _ string, call MachineNodeCall) {
		MachineNodeDoctor(w, r, d, call, "node.doctor", nodeDoctorReportTimeout)
	}))
	mux.HandleFunc("POST /api/v1/machines/{mid}/doctor/fix", d.WithMachine(func(w http.ResponseWriter, r *http.Request, _ string, call MachineNodeCall) {
		MachineNodeDoctor(w, r, d, call, "node.doctor.fix", nodeDoctorFixTimeout)
	}))
}

// MachineNodeDoctor relays method to the machine's node and returns the report as it is. It is
// named with the Machine prefix so the root package does not name the readiness component's
// NodeDoctor test hook (component-test-hooks guard).
func MachineNodeDoctor(w http.ResponseWriter, r *http.Request, d MachineOpsDeps, call MachineNodeCall, method string, timeout time.Duration) {
	if !d.FullDevice(r) {
		writeErr(w, http.StatusForbidden, errors.New("a computer's self-check needs a full device"))
		return
	}
	params := nodeDoctorParams{}
	if lang := i18n.FromRequest(r); lang != "" {
		params.Locale = string(lang)
	}
	out, ok := call(w, r, method, params, timeout, "", nil)
	if !ok {
		return
	}
	writeRawJSON(w, out)
}
