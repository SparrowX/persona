package httpauth

import (
	"context"
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/i18n"
)

// MachineTrustCaller is the small principal slice the confirm/reject authorization needs. The root
// classifies the request principal (its full-device/pairing-code distinction and the audit actor),
// so the trust permission rule stays in the hub root alongside its other callers.
type MachineTrustCaller = machineTrustCaller

type machineTrustCaller struct {
	// Actor is who confirmed or rejected: the device credential id, or "master" for hub.json's token.
	Actor string
	// Allowed reports a signed-in full device (not a pairing code's stand-in) or hub.json's token.
	Allowed bool
}

// MachineTrustOKResponse is the shared {"ok":true} answer for confirm and reject.
type MachineTrustOKResponse = machineTrustOKResponse

type machineTrustOKResponse struct {
	OK bool `json:"ok"`
}

// MachineTrustDeps binds POST /api/v1/machines/{id}/confirm and .../reject to the Hub's trust core.
// Registration, error mapping and the typed wire record live here; every collaborator is a narrow
// function port the root supplies. Exported alias over an unexported struct keeps the application
// layer at zero app-exported-record growth.
type MachineTrustDeps = machineTrustDeps

type machineTrustDeps struct {
	Caller func(r *http.Request) MachineTrustCaller

	// IsRevoked reports a computer the compromised-node revocation book already holds.
	IsRevoked func(id string) bool

	// Confirm makes a pending computer the user's; false when it was not pending.
	Confirm func(ctx context.Context, id, actor string) (bool, error)
	// Reject removes a pending computer as the named actor with the "reject" audit action.
	Reject func(ctx context.Context, id, actor, action string) error

	// LocalMachine / KnownEntry report whether the computer is a live machine or a hub.json entry,
	// used to distinguish a missing computer (404) from one that is merely not pending (409).
	LocalMachine func(id string) bool
	KnownEntry   func(id string) bool

	// ErrNotPending is the root sentinel reject returns for a computer that is not waiting.
	ErrNotPending error
	// ErrKeeperAway is the root sentinel for the manager keeping the machine being offline.
	ErrKeeperAway error
}

type machineTrustRoutes struct {
	d MachineTrustDeps
}

// RegisterMachineTrustRoutes mounts the two trust decision routes on the protected api mux, at the
// same point in registerAPIRoutes as the old h.machineTrustRoutes registrar.
func RegisterMachineTrustRoutes(mux *http.ServeMux, d MachineTrustDeps) {
	r := &machineTrustRoutes{d: d}
	mux.HandleFunc("POST /api/v1/machines/{id}/confirm", r.confirm)
	mux.HandleFunc("POST /api/v1/machines/{id}/reject", r.reject)
}

func (r *machineTrustRoutes) confirm(w http.ResponseWriter, req *http.Request) {
	p := r.d.Caller(req)
	if !p.Allowed {
		writeErrCode(w, http.StatusForbidden, "forbidden", i18n.Err("hub-machine_trust.confirm_forbidden"))
		return
	}
	id := req.PathValue("id")
	if r.d.IsRevoked(id) {
		writeErrCode(w, http.StatusForbidden, "machine_revoked", errors.New("machine is revoked"))
		return
	}
	ok, err := r.d.Confirm(req.Context(), id, p.Actor)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	if !ok && !r.d.LocalMachine(id) && !r.d.KnownEntry(id) {
		writeErrCode(w, http.StatusNotFound, "not_found", i18n.Err("hub-machine_trust.no_machine"))
		return
	}
	// A confirmed one again is fine.
	writeJSON(w, MachineTrustOKResponse{OK: true})
}

func (r *machineTrustRoutes) reject(w http.ResponseWriter, req *http.Request) {
	p := r.d.Caller(req)
	if !p.Allowed {
		writeErrCode(w, http.StatusForbidden, "forbidden", i18n.Err("hub-machine_trust.reject_forbidden"))
		return
	}
	id := req.PathValue("id")
	err := r.d.Reject(req.Context(), id, p.Actor, "reject")
	switch {
	case errors.Is(err, r.d.ErrNotPending):
		if !r.d.LocalMachine(id) && !r.d.KnownEntry(id) {
			writeErrCode(w, http.StatusNotFound, "not_found", i18n.Err("hub-machine_trust.no_machine"))
			return
		}
		writeErrCode(w, http.StatusConflict, "not_pending", err)
	case errors.Is(err, r.d.ErrKeeperAway): // the manager that keeps it is away (machines_kept.go)
		writeErrCode(w, http.StatusServiceUnavailable, "assistant_offline", err)
	case err != nil:
		writeErr(w, http.StatusInternalServerError, err)
	default:
		writeJSON(w, MachineTrustOKResponse{OK: true})
	}
}
