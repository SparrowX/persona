package httpauth

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Machine toolchain profile: the on-demand read-only development toolchain and environment for a
// machine. Full devices only: the response names local executable paths and runtime capabilities,
// so answer-only devices and extension tokens are refused before the node hears of the request.
// The root keeps machine resolution and the node RPC; this file owns registration, query parsing,
// the typed params record and response orchestration.

const machineToolchainTimeout = 20 * time.Second

// RegisterMachineToolchainRoutes mounts GET /api/v1/machines/{mid}/toolchain on the protected app
// api mux, at the same point in registerAPIRoutes as the old h.machineToolchainRoutes registrar.
func RegisterMachineToolchainRoutes(mux *http.ServeMux, d MachineOpsDeps) {
	mux.HandleFunc("GET /api/v1/machines/{mid}/toolchain", d.WithMachine(func(w http.ResponseWriter, r *http.Request, _ string, call MachineNodeCall) {
		MachineToolchain(w, r, d, call)
	}))
}

// MachineToolchain answers GET .../toolchain for one resolved machine.
func MachineToolchain(w http.ResponseWriter, r *http.Request, d MachineOpsDeps, call MachineNodeCall) {
	if !d.FullDevice(r) {
		writeErr(w, http.StatusForbidden, errors.New("a computer's toolchain profile needs a full device"))
		return
	}
	params := proto.MachineToolchainParams{Refresh: parseToolchainRefresh(r.URL.Query().Get("refresh"))}
	out, ok := call(w, r, proto.MethodMachineToolchain, params, machineToolchainTimeout, "", nil)
	if !ok {
		return
	}
	writeRawJSON(w, out)
}

// parseToolchainRefresh reads the optional ?refresh=1 switch; only the explicit truthy spellings
// force a fresh probe.
func parseToolchainRefresh(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes":
		return true
	default:
		return false
	}
}
