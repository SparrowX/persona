package httpauth

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Machine storage monitoring, on-demand bounded hotspot analysis and confirmation-gated
// selective cleanup (#12349). All routes require full device credentials (never watch
// answer-only tokens or extension tokens). Cleanup requests are validated against the closed
// proto.StorageCleanupTargetIDs allowlist and must specify either dry_run=true (preview) or
// confirm=true before reaching the node. The root keeps machine resolution and the node RPC;
// this file owns registration, decoding/validation, response assembly and error mapping.

const (
	machineStorageTimeout         = 15 * time.Second
	machineStorageHotspotsTimeout = 45 * time.Second
	// Must stay comfortably above the node's overall cleanup deadline (90s in internal/node)
	// so multi-target cleanups always truncate and return per-item results before the hub RPC times out.
	machineStorageCleanupTimeout = 120 * time.Second
	storageCleanupBodyLimit      = 8 << 10
)

// machineStorageParams is the empty params object the storage report node method accepts.
type machineStorageParams struct{}

// RegisterMachineStorageRoutes mounts the three storage routes on the protected app api mux,
// at the same point in registerAPIRoutes as the old h.machineStorageRoutes registrar.
func RegisterMachineStorageRoutes(mux *http.ServeMux, d MachineOpsDeps) {
	mux.HandleFunc("GET /api/v1/machines/{mid}/storage", d.WithMachine(func(w http.ResponseWriter, r *http.Request, id string, call MachineNodeCall) {
		MachineStorage(w, r, d, id, call)
	}))
	mux.HandleFunc("GET /api/v1/machines/{mid}/storage/hotspots", d.WithMachine(func(w http.ResponseWriter, r *http.Request, id string, call MachineNodeCall) {
		MachineStorageHotspots(w, r, d, id, call)
	}))
	mux.HandleFunc("POST /api/v1/machines/{mid}/storage/cleanup", d.WithMachine(func(w http.ResponseWriter, r *http.Request, id string, call MachineNodeCall) {
		MachineStorageCleanup(w, r, d, id, call)
	}))
}

func requireStorageFullRole(d MachineOpsDeps, w http.ResponseWriter, r *http.Request) bool {
	if !d.FullDevice(r) {
		writeErrCode(w, http.StatusForbidden, proto.CodeReadOnly, errors.New("machine storage inspection and cleanup require full device credentials"))
		return false
	}
	return true
}

// MachineStorage answers GET .../storage for one resolved machine.
func MachineStorage(w http.ResponseWriter, r *http.Request, d MachineOpsDeps, machineID string, call MachineNodeCall) {
	if !requireStorageFullRole(d, w, r) {
		return
	}
	raw, ok := call(w, r, proto.MethodMachineStorage, machineStorageParams{}, machineStorageTimeout, "devices-diagnosis.node_outdated", nil)
	if !ok {
		return
	}
	var rep proto.MachineStorageReport
	if err := json.Unmarshal(raw, &rep); err != nil {
		writeRawJSON(w, raw)
		return
	}
	rep.MachineID = machineID
	writeJSON(w, rep)
}

// MachineStorageHotspots answers GET .../storage/hotspots for one resolved machine.
func MachineStorageHotspots(w http.ResponseWriter, r *http.Request, d MachineOpsDeps, machineID string, call MachineNodeCall) {
	if !requireStorageFullRole(d, w, r) {
		return
	}
	var params proto.StorageHotspotsParams
	if v := r.URL.Query().Get("timeout_ms"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			params.TimeoutMS = n
		}
	}
	if v := r.URL.Query().Get("max_depth"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			params.MaxDepth = n
		}
	}
	raw, ok := call(w, r, proto.MethodMachineStorageHotspots, params, machineStorageHotspotsTimeout, "devices-diagnosis.node_outdated", nil)
	if !ok {
		return
	}
	var rep proto.MachineStorageHotspotsReport
	if err := json.Unmarshal(raw, &rep); err != nil {
		writeRawJSON(w, raw)
		return
	}
	rep.MachineID = machineID
	writeJSON(w, rep)
}

// MachineStorageCleanup answers POST .../storage/cleanup for one resolved machine.
func MachineStorageCleanup(w http.ResponseWriter, r *http.Request, d MachineOpsDeps, machineID string, call MachineNodeCall) {
	if !requireStorageFullRole(d, w, r) {
		return
	}
	var in proto.StorageCleanupParams
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, storageCleanupBodyLimit)).Decode(&in); err != nil || len(in.Targets) == 0 {
		writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("at least one allowlisted cleanup target is required"))
		return
	}
	for _, id := range in.Targets {
		if !slices.Contains(proto.StorageCleanupTargetIDs, id) {
			writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("unknown or disallowed cleanup target: "+id))
			return
		}
	}
	if !in.DryRun && !in.Confirm {
		writeErrCode(w, http.StatusBadRequest, "confirmation_required", errors.New("cleanup requires dry_run=true or confirm=true"))
		return
	}
	raw, ok := call(w, r, proto.MethodMachineStorageCleanup, in, machineStorageCleanupTimeout, "devices-diagnosis.node_outdated", nil)
	if !ok {
		return
	}
	var res proto.StorageCleanupResult
	if err := json.Unmarshal(raw, &res); err != nil {
		writeRawJSON(w, raw)
		return
	}
	res.MachineID = machineID
	if !in.DryRun {
		cleaned := 0
		for _, it := range res.Items {
			if it.Status == proto.StorageCleanupCleaned {
				cleaned++
			}
		}
		d.Logf("[%s] storage cleanup: %d of %d targets cleaned, %d bytes freed", machineID, cleaned, len(in.Targets), res.FreedBytes)
	}
	writeJSON(w, res)
}
