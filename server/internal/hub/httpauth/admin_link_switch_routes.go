package httpauth

import (
	"context"
	"net/http"
	"net/url"

	"github.com/nwverse/persona/server/internal/i18n"
)

// AdminLinkSwitchDeps binds POST /api/v1/admin/machines/{mid}/link-switch to the Hub's machine
// ownership, startup wait and admin HTTP relay. The route only rewrites the request to the
// manager-facing path and forwards it; every collaborator is a narrow function port the root
// supplies. Exported alias over an unexported struct keeps app-exported-record growth at zero.
type AdminLinkSwitchDeps = adminLinkSwitchDeps

type adminLinkSwitchDeps struct {
	// Owner reports the manager that carries machine mid.
	Owner func(mid string) string
	// WaitForDevices bounds the wait for the assigned manager to report during hub startup.
	WaitForDevices func(ctx context.Context, owner string) error
	// LocalMachine reports whether the hub currently has the computer (nil-safe bool adapter).
	LocalMachine func(mid string) bool
	// Forward relays the rewritten request to the machine's manager over the admin bus channel.
	Forward func(w http.ResponseWriter, r *http.Request, owner string)
}

// RegisterAdminLinkSwitchRoute mounts the authenticated admin link-switch relay on the closed,
// signed-in admin mux, at the same point in adminRoutes as the old h.adminLinkSwitchRoutes call.
func RegisterAdminLinkSwitchRoute(mux *http.ServeMux, d AdminLinkSwitchDeps) {
	mux.HandleFunc("POST /api/v1/admin/machines/{mid}/link-switch", func(w http.ResponseWriter, r *http.Request) {
		mid := r.PathValue("mid")
		owner := d.Owner(mid)
		_ = d.WaitForDevices(r.Context(), owner) // the hub just started: the manager is on its way (bounded), and its machines
		if !d.LocalMachine(mid) {
			writeErr(w, http.StatusNotFound, i18n.Err("devices-api.unknown_machine"))
			return
		}
		r = r.Clone(r.Context())
		r.URL.Path = "/api/v1/machines/" + mid + "/link-switch"
		r.URL.RawPath = "/api/v1/machines/" + url.PathEscape(mid) + "/link-switch"
		r.Header.Del("X-Persona-CSRF") // the admin session's own, not the manager's business
		d.Forward(w, r, owner)
	})
}
