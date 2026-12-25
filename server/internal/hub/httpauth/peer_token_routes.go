package httpauth

import (
	"context"
	"errors"
	"net/http"
)

// POST /api/v1/admin/cli/bus-token rotates a component or carrier bus credential. The route is mounted on the
// pre-sign-in admin mux (h.peerTokenRoutes in admin.go) and authenticates itself with the master token over
// loopback. The hub root owns the identity validation, the store rotation and the post-revocation bus hang-up;
// this file owns the request record, the loopback/master-token gate, response orchestration and error mapping.

// PeerTokenRequest is the bus-token request body; the root's CLI client posts the same record.
type PeerTokenRequest = peerTokenRequest

type peerTokenRequest struct {
	Role string `json:"role"`
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

// PeerTokenResult is the rotated token answer.
type PeerTokenResult = peerTokenResult

type peerTokenResult struct {
	Token string `json:"token"`
}

// PeerTokenDeps binds the bus-token route to the hub root.
type PeerTokenDeps = peerTokenDeps

type peerTokenDeps struct {
	// Authorize reports whether the request arrives over loopback with the hub master token.
	Authorize func(r *http.Request) bool
	// Validate applies the local hub configuration rules to the requested peer identity.
	Validate func(req PeerTokenRequest) error
	// Rotate replaces the bus identity token in the store and returns the new plaintext token.
	Rotate func(ctx context.Context, req PeerTokenRequest) (string, error)
	// Rotated broadcasts the ownership change and hangs up the peer's bus connection with the revoked code.
	Rotated func(id string)
}

// ErrPeerTokenStoreUnavailable is Rotate's classification when the configured store cannot rotate bus identities.
var ErrPeerTokenStoreUnavailable = errors.New("bus token store is unavailable")

// ErrPeerRoleConflict is Rotate's classification when the identity already exists under another role.
var ErrPeerRoleConflict = errors.New("bus identity already has a different role")

// RegisterPeerTokenRoutes mounts POST /api/v1/admin/cli/bus-token on the pre-sign-in admin mux, at the same
// call point as the old h.peerTokenRoutes registrar.
func RegisterPeerTokenRoutes(mux *http.ServeMux, d PeerTokenDeps) {
	mux.HandleFunc("POST /api/v1/admin/cli/bus-token", func(w http.ResponseWriter, r *http.Request) {
		if !d.Authorize(r) {
			writeErrCode(w, http.StatusForbidden, "forbidden",
				errors.New("bus token rotation needs the master token over loopback"))
			return
		}
		var req PeerTokenRequest
		if !ReadAdminJSON(w, r, &req) {
			return
		}
		if err := d.Validate(req); err != nil {
			writeErr(w, http.StatusBadRequest, err)
			return
		}
		token, err := d.Rotate(r.Context(), req)
		switch {
		case errors.Is(err, ErrPeerTokenStoreUnavailable):
			writeErr(w, http.StatusServiceUnavailable, err)
			return
		case errors.Is(err, ErrPeerRoleConflict):
			writeErr(w, http.StatusConflict, err)
			return
		case err != nil:
			writeErr(w, http.StatusInternalServerError, err)
			return
		}
		d.Rotated(req.ID)
		writeJSON(w, PeerTokenResult{Token: token})
	})
}
