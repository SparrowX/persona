package main

import (
	"errors"
	"net/http"
	"strings"

	"github.com/nwverse/persona/sdk/go/ext"

	"github.com/nwverse/persona-extensions/extensions/health/internal/devices"
)

type compatTellExecutedRequest struct {
	TellID         string `json:"tell_id"`
	ExecutionID    string `json:"execution_id"`
	ConversationID string `json:"conversation_id,omitempty"`
}

// compatTellExecuted records the host's execution fact for one delivered Tell.
// The caller identity is reconstructed from the trusted initialization pin and
// the authenticated Manager transport; the body cannot set installation,
// space or approval.
func (svc *service) compatTellExecuted(w http.ResponseWriter, r *http.Request) {
	lang := svc.compatLanguage(r)
	var req compatTellExecutedRequest
	if err := compatDecodeJSON(r, w, 1<<16, &req, true, true); err != nil {
		compatWriteError(w, http.StatusBadRequest, "invalid_params", compatMessage(lang, "compat.error.entry"))
		return
	}
	req.TellID = strings.TrimSpace(req.TellID)
	req.ExecutionID = strings.TrimSpace(req.ExecutionID)
	if req.TellID == "" || req.ExecutionID == "" {
		compatWriteError(w, http.StatusBadRequest, "invalid_params", "tell_id and execution_id are required")
		return
	}
	dev := svc.currentDevices()
	if dev == nil || dev.TellInbox() == nil {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		return
	}
	installation := svc.hostInstallationRef()
	if installation == "" {
		compatWriteError(w, http.StatusServiceUnavailable, "internal", "installation not initialized")
		return
	}
	caller, err := devices.BindCaller(installation, devices.HealthSpaceID,
		req.ConversationID, devices.SourceTool)
	if err != nil {
		compatWriteError(w, http.StatusForbidden, "forbidden", "verified Health caller required")
		return
	}
	tell, err := dev.TellInbox().MarkExecuted(r.Context(), caller, req.TellID, req.ExecutionID)
	if err != nil {
		var coded *ext.Error
		switch {
		case errors.As(err, &coded):
			status := http.StatusBadRequest
			switch coded.Code {
			case "not_found":
				status = http.StatusNotFound
			case "permission_denied":
				status = http.StatusForbidden
			case "conflict":
				status = http.StatusConflict
			}
			compatWriteError(w, status, coded.Code, coded.Message)
		case errors.Is(err, devices.ErrNotFound):
			compatWriteError(w, http.StatusNotFound, "not_found", "tell not found")
		case errors.Is(err, devices.ErrSessionMismatch), errors.Is(err, devices.ErrUnverifiedCaller),
			errors.Is(err, devices.ErrSpaceMismatch):
			compatWriteError(w, http.StatusForbidden, "forbidden", "verified Health caller required")
		case errors.Is(err, devices.ErrInvalidTransition):
			compatWriteError(w, http.StatusConflict, "conflict", "invalid tell state transition")
		default:
			compatWriteError(w, http.StatusServiceUnavailable, "internal", compatMessage(lang, "compat.error.unavailable"))
		}
		return
	}
	compatWriteJSON(w, http.StatusOK, struct {
		OK    bool   `json:"ok"`
		ID    string `json:"id"`
		State string `json:"state"`
	}{OK: true, ID: tell.ID, State: string(tell.State)})
}
