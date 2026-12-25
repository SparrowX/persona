package hub

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/proto"
)

// Machine storage monitoring, on-demand bounded hotspot analysis, and confirmation-gated
// selective cleanup (#12349). The three app routes below are registered in hub/httpauth behind
// MachineOpsDeps. The git-storage reclaim forward (forwardMachineGitStorage) stays in the root
// because assistant_link.go mounts it on the manager relay patterns; both entry points share
// requireStorageFullRole. All routes require full device credentials (never watch answer-only
// tokens or extension tokens).

func (h *Hub) machineStorageRoutes(api *http.ServeMux) {
	httpauth.RegisterMachineStorageRoutes(api, h.machineOpsDeps())
}

func (h *Hub) forwardMachineGitStorage() http.HandlerFunc {
	return h.withMachine(func(w http.ResponseWriter, r *http.Request, _ *Machine) {
		if !h.requireStorageFullRole(w, r) {
			return
		}
		if r.Method == http.MethodPost {
			in, ok := proto.DecodeStorageReclaim(http.MaxBytesReader(w, r.Body, proto.StorageReclaimBodyLimit))
			if !ok {
				writeErrCode(w, http.StatusBadRequest, "invalid_storage_selection", errors.New(http.StatusText(http.StatusBadRequest)))
				return
			}
			body, _ := json.Marshal(in)
			r = withBody(r, body)
			if in.Confirm {
				if id, ok := h.owner(w, r, h.byMachine); ok {
					h.forwardSend(w, r, id)
				}
				return
			}
		}
		h.forwardOwned(w, r, h.byMachine)
	})
}

func (h *Hub) requireStorageFullRole(w http.ResponseWriter, r *http.Request) bool {
	if principalOf(r.Context()).Role != roleFull {
		writeErrCode(w, http.StatusForbidden, proto.CodeReadOnly, errors.New("machine storage inspection and cleanup require full device credentials"))
		return false
	}
	return true
}

// getMachineStorage is the white-box seam machine_storage_test.go calls directly.
func (h *Hub) getMachineStorage(w http.ResponseWriter, r *http.Request) {
	h.withMachine(func(w http.ResponseWriter, r *http.Request, m *Machine) {
		httpauth.MachineStorage(w, r, h.machineOpsDeps(), m.cfg.ID, h.machineNodeCall(m))
	})(w, r)
}

// getMachineStorageHotspots is the white-box seam machine_storage_test.go calls directly.
func (h *Hub) getMachineStorageHotspots(w http.ResponseWriter, r *http.Request) {
	h.withMachine(func(w http.ResponseWriter, r *http.Request, m *Machine) {
		httpauth.MachineStorageHotspots(w, r, h.machineOpsDeps(), m.cfg.ID, h.machineNodeCall(m))
	})(w, r)
}

// postMachineStorageCleanup is the white-box seam machine_storage_test.go calls directly.
func (h *Hub) postMachineStorageCleanup(w http.ResponseWriter, r *http.Request) {
	h.withMachine(func(w http.ResponseWriter, r *http.Request, m *Machine) {
		httpauth.MachineStorageCleanup(w, r, h.machineOpsDeps(), m.cfg.ID, h.machineNodeCall(m))
	})(w, r)
}
