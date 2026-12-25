package httpauth

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Unauthenticated, loopback-only extension sign-in callbacks. The hub root keeps the loopback
// source classification and the manager dispatch; this file owns the two route registrations and
// passes the request language, the direct-loopback verdict and the dispatch port to the callback
// handlers. It never reflects any user, query or extension string into HTML.

// LoopbackAuthDeps binds the two callback routes to the hub root.
type LoopbackAuthDeps = loopbackAuthDeps

type loopbackAuthDeps struct {
	// Lang is the request's response language.
	Lang func(r *http.Request) i18n.Lang
	// DirectLoopback reports a non-forwarded request that arrived from loopback.
	DirectLoopback func(r *http.Request) bool
	// Dispatch relays the callback to the extension's manager and returns its outcome.
	Dispatch func(ctx context.Context, params extwire.LoopbackAuthCallbackParams) extwire.LoopbackAuthOutcome
}

// RegisterLoopbackAuthRoutes mounts the extension-loopback and fixed OAuth callback routes on the
// public root mux (before the authenticated api mux), at the same point in routes as the old
// h.extensionLoopbackAuthRoutes registrar.
func RegisterLoopbackAuthRoutes(mux *http.ServeMux, d LoopbackAuthDeps) {
	mux.HandleFunc("GET /api/v1/auth/extension-loopback/{token}", func(w http.ResponseWriter, r *http.Request) {
		LoopbackCallback(w, r, d.Lang(r), d.DirectLoopback(r), d.Dispatch)
	})
	mux.HandleFunc("GET /api/v1/auth/oauth/callback", func(w http.ResponseWriter, r *http.Request) {
		OAuthCallback(w, r, d.Lang(r), d.Dispatch)
	})
}
