package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/proto"
)

const readSettingsKey = "sessions.read_settings"

type readSettings struct {
	Manual bool `json:"manual"`
}

// readSettingsRoutes mounts the read-settings routes in httpauth at the same point in
// registerAPIRoutes as before. The root keeps the setting store, the read decision and the change
// broadcast.
func (h *Hub) readSettingsRoutes(api *http.ServeMux) {
	httpauth.RegisterReadSettingsRoutes(api, h.readSettingsDeps())
}

func (h *Hub) readSettingsDeps() httpauth.ReadSettingsDeps {
	return httpauth.ReadSettingsDeps{
		IsFull:         func(r *http.Request) bool { return principalOf(r.Context()).Role == roleFull },
		StoreAvailable: func() bool { return h.store != nil },
		ReadManual:     h.manualRead,
		SaveManual:     h.saveManualRead,
	}
}

// putReadSettings is the white-box seam manual_read_test.go calls directly; the HTTP behavior lives
// in httpauth.
func (h *Hub) putReadSettings(w http.ResponseWriter, r *http.Request) {
	httpauth.PutReadSettings(w, r, h.readSettingsDeps())
}

func (h *Hub) manualRead(ctx context.Context) (bool, error) {
	if h.store == nil {
		return false, nil
	}
	var set readSettings
	_, err := h.store.Setting(ctx, readSettingsKey, &set)
	return set.Manual, err
}

// One Hub decision for every session owner. Keep automatic marks working if the store cannot be read.
func (h *Hub) allowSeen(ctx context.Context, explicit bool) bool {
	if explicit {
		return true
	}
	manual, err := h.manualRead(ctx)
	if err != nil {
		h.logf("read settings: %v", err)
		return true
	}
	return !manual
}

func (h *Hub) saveManualRead(ctx context.Context, manual bool) error {
	if err := h.store.PutSetting(ctx, readSettingsKey, readSettings{Manual: manual}); err != nil {
		return err
	}
	h.broadcast(proto.NewReadSettingsEvent(manual))
	return nil
}

func (h *Hub) postSeen(w http.ResponseWriter, r *http.Request, _ *Machine) {
	id, ok := h.owner(w, r, h.bySession)
	if !ok {
		return
	}
	// Read the explicit mark before forwarding, preserving the HTTP request for the session owner.
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<10))
	if err != nil {
		writeBodyErr(w, err, err)
		return
	}
	var body readSettings
	if err := json.NewDecoder(bytes.NewReader(raw)).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
		writeBodyErr(w, err, err)
		return
	}
	if !h.allowSeen(r.Context(), body.Manual) {
		writeJSON(w, proto.SeenResponse{OK: true, Recorded: false})
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	r.ContentLength = int64(len(raw))
	h.forwardHTTP(w, r, id)
}
