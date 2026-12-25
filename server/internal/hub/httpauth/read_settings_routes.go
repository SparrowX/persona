package httpauth

import (
	"context"
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/proto"
)

// Read-settings routes: one Hub decision for every session owner on whether items are marked read
// automatically. The root keeps the setting store and the change broadcast; this file owns the
// full-credential gate, the database check, the typed request record and the error mapping.

type readSettingsUpdateRequest struct {
	Manual *bool `json:"manual"`
}

// ReadSettingsDeps binds the GET/PUT /api/v1/read-settings routes to the hub root.
type ReadSettingsDeps = readSettingsDeps

type readSettingsDeps struct {
	// IsFull reports whether the request principal may change the setting (a full device).
	IsFull func(r *http.Request) bool
	// StoreAvailable reports whether the hub has its database configured.
	StoreAvailable func() bool
	// ReadManual returns the persisted manual-read switch; without a store it is false.
	ReadManual func(ctx context.Context) (bool, error)
	// SaveManual persists the switch and broadcasts the change event.
	SaveManual func(ctx context.Context, manual bool) error
}

// RegisterReadSettingsRoutes mounts the two routes on the protected app api mux, at the same point
// in registerAPIRoutes as the old h.readSettingsRoutes registrar.
func RegisterReadSettingsRoutes(mux *http.ServeMux, d ReadSettingsDeps) {
	mux.HandleFunc("GET /api/v1/read-settings", func(w http.ResponseWriter, r *http.Request) {
		manual, err := d.ReadManual(r.Context())
		if err != nil {
			writeErr(w, http.StatusServiceUnavailable, err)
			return
		}
		writeJSON(w, proto.ReadSettingsResponse{Manual: manual, CanWrite: d.IsFull(r)})
	})
	mux.HandleFunc("PUT /api/v1/read-settings", func(w http.ResponseWriter, r *http.Request) {
		PutReadSettings(w, r, d)
	})
}

// PutReadSettings answers PUT /api/v1/read-settings. The hub root keeps a one-line method seam of
// the same name for its white-box tests that call the handler directly.
func PutReadSettings(w http.ResponseWriter, r *http.Request, d ReadSettingsDeps) {
	if !d.IsFull(r) {
		writeErr(w, http.StatusForbidden, errors.New("a device that may only answer cannot change how items are marked read"))
		return
	}
	if !d.StoreAvailable() {
		writeErr(w, http.StatusServiceUnavailable, errors.New("the read setting needs the database"))
		return
	}
	var body readSettingsUpdateRequest
	if err := decodeJSONBody(w, r, &body, 4<<10); err != nil || body.Manual == nil {
		writeBodyErr(w, err, errors.New("manual is required"))
		return
	}
	if err := d.SaveManual(r.Context(), *body.Manual); err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	writeJSON(w, proto.ReadSettingsResponse{Manual: *body.Manual, CanWrite: true})
}
