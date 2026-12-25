package httpauth

import (
	"context"
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/db"
)

// The phone write-queue list and cancel routes. The hub root owns queue persistence, the claim
// state machine and the cancellation decision; this file owns registration, the typed list record,
// response orchestration and the status mapping of the cancellation outcomes.

// PhoneWriteList is the GET /api/v1/phone/write-queue answer.
type PhoneWriteList = phoneWriteList

type phoneWriteList struct {
	Items        []db.PhoneWrite `json:"items"`
	PendingCount int             `json:"pending_count"`
}

// Cancellation outcomes the root state machine returns; the route maps them to the same statuses
// and bodies the old h.cancelPhoneWrite mapping produced.
var (
	ErrPhoneWriteIDRequired  = errors.New("id is required")
	ErrPhoneWriteUnavailable = errors.New("phone write queue unavailable: no database")
	ErrPhoneWriteNotFound    = errors.New("no such phone write")
	ErrPhoneWriteNotQueued   = errors.New("only a queued phone write can be cancelled")
)

// PhoneWriteDeps binds the queue routes to the hub root.
type PhoneWriteDeps = phoneWriteDeps

type phoneWriteDeps struct {
	// List returns the queued writes (or only id when given) and the pending count.
	List func(ctx context.Context, id string) (PhoneWriteList, error)
	// Cancel cancels one write and returns it; the returned error classifies the outcome.
	Cancel func(ctx context.Context, id string) (*db.PhoneWrite, error)
}

// RegisterPhoneWriteRoutes mounts GET /api/v1/phone/write-queue and
// POST /api/v1/phone/write-queue/{id}/cancel on the protected app api mux, at the same point in
// registerAPIRoutes as the old h.phoneWriteRoutes registrar.
func RegisterPhoneWriteRoutes(mux *http.ServeMux, d PhoneWriteDeps) {
	mux.HandleFunc("GET /api/v1/phone/write-queue", func(w http.ResponseWriter, r *http.Request) {
		list, err := d.List(r.Context(), r.URL.Query().Get("id"))
		if err != nil {
			writeErr(w, http.StatusServiceUnavailable, err)
			return
		}
		writeJSON(w, list)
	})
	mux.HandleFunc("POST /api/v1/phone/write-queue/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		write, err := d.Cancel(r.Context(), r.PathValue("id"))
		if err != nil {
			writeErr(w, phoneWriteCancelStatus(err), err)
			return
		}
		writeJSON(w, write)
	})
}

// phoneWriteCancelStatus maps the root cancellation outcomes to their HTTP statuses; any other
// store failure is the same 503 the route used before.
func phoneWriteCancelStatus(err error) int {
	switch {
	case errors.Is(err, ErrPhoneWriteIDRequired):
		return http.StatusBadRequest
	case errors.Is(err, ErrPhoneWriteNotFound):
		return http.StatusNotFound
	case errors.Is(err, ErrPhoneWriteNotQueued):
		return http.StatusConflict
	default:
		return http.StatusServiceUnavailable
	}
}
