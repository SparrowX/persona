package httpauth

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
)

// PUT /api/v1/phone/primary chooses the device that takes phone calls first. The hub root owns the
// primary setting, the candidate view and the queued-write wake; this file owns request validation,
// the typed request record and the status/code mapping.

// phonePrimaryUpdateRequest is PUT /api/v1/phone/primary's body. credential_id is required; "" is
// Automatic and must be sent explicitly.
type phonePrimaryUpdateRequest struct {
	CredentialID *string `json:"credential_id"`
}

// PhonePrimaryDeps binds the primary-device route to the hub root.
type PhonePrimaryDeps = phonePrimaryDeps

type phonePrimaryDeps struct {
	// Choose validates the trimmed credential against the active phone-offering devices, persists
	// it under phone.primary, updates the in-memory choice and wakes queued writes, then returns the
	// view to answer. It returns ErrNoDatabase without a store and ErrPhonePrimaryNotCandidate for
	// a credential that is not a current candidate.
	Choose func(ctx context.Context, credentialID string) (PhonePrimaryView, error)
}

// ErrPhonePrimaryNotCandidate is Choose's classification of a credential that cannot take phone calls.
var ErrPhonePrimaryNotCandidate = errors.New("credential is not a phone candidate")

// RegisterPhonePrimaryRoutes mounts PUT /api/v1/phone/primary on the protected app api mux, at the
// same point in registerAPIRoutes as the old h.phonePrimaryRoutes registrar.
func RegisterPhonePrimaryRoutes(mux *http.ServeMux, d PhonePrimaryDeps) {
	mux.HandleFunc("PUT /api/v1/phone/primary", func(w http.ResponseWriter, r *http.Request) {
		var body phonePrimaryUpdateRequest
		if err := decodeJSONBody(w, r, &body, 4<<10); err != nil || body.CredentialID == nil {
			writeBodyErr(w, err, errors.New("credential_id is required"))
			return
		}
		id := strings.TrimSpace(*body.CredentialID)
		view, err := d.Choose(r.Context(), id)
		if err != nil {
			switch {
			case errors.Is(err, ErrNoDatabase):
				writeErr(w, http.StatusServiceUnavailable, err)
			case errors.Is(err, ErrPhonePrimaryNotCandidate):
				writeErrCode(w, http.StatusConflict, "not_a_phone", i18n.Err("hub-phone_primary.not_candidate"))
			default:
				writeErr(w, http.StatusInternalServerError, err)
			}
			return
		}
		writeJSON(w, view)
	})
}
