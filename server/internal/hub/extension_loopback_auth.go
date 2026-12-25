package hub

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
)

// extensionLoopbackAuthRoutes mounts the hub's unauthenticated, loopback-only OAuth callback route
// for same-machine Web extension sign-in in httpauth. It never reflects any user, query, or extension
// string into HTML. The root keeps the loopback source classification and the manager dispatch.
func (h *Hub) extensionLoopbackAuthRoutes(mux *http.ServeMux) {
	httpauth.RegisterLoopbackAuthRoutes(mux, httpauth.LoopbackAuthDeps{
		Lang: h.requestLang,
		DirectLoopback: func(r *http.Request) bool {
			_, forwarded := forwardedOf(r)
			return !forwarded && h.sourceOf(r) == sourceLoopback
		},
		Dispatch: h.dispatchLoopbackAuthCallback,
	})
}

func (h *Hub) dispatchLoopbackAuthCallback(ctx context.Context, params extwire.LoopbackAuthCallbackParams) extwire.LoopbackAuthOutcome {
	candidates := h.loopbackCallbackManagers(ctx)
	if len(candidates) == 0 {
		return extwire.LoopbackOutcomeFailed
	}
	anyOffline := false
	for _, c := range candidates {
		var res extwire.LoopbackAuthCallbackResult
		if err := callExtensionManager(ctx, busConnCaller{c: c}, extwire.HubExtensionAuthLoopbackCallback, params, &res); err != nil {
			anyOffline = true
			continue
		}
		if res.Outcome == extwire.LoopbackOutcomeInvalidOrExpired {
			continue
		}
		if res.Outcome.Valid() {
			return res.Outcome
		}
		return extwire.LoopbackOutcomeFailed
	}
	if anyOffline {
		return extwire.LoopbackOutcomeFailed
	}
	return extwire.LoopbackOutcomeInvalidOrExpired
}

type busConnCaller struct {
	c *busConn
}

func (b busConnCaller) Call(ctx context.Context, method string, params, out any) error {
	if b.c == nil || b.c.ident.Role != bus.RoleManager {
		return errBusOffline
	}
	return b.c.peer.Call(ctx, method, params, out)
}

func (h *Hub) loopbackCallbackManagers(ctx context.Context) []*busConn {
	seen := map[string]bool{}
	var out []*busConn
	add := func(id string) {
		if id == "" || seen[id] {
			return
		}
		if c := h.busConnOf(id); c != nil && c.ident.Role == bus.RoleManager {
			seen[id] = true
			out = append(out, c)
		}
	}
	add(h.defaultOwner(ctx))
	for _, p := range h.busRoster() {
		if p.Role == bus.RoleManager {
			add(p.ID)
		}
	}
	return out
}
