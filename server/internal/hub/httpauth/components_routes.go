package httpauth

import (
	"net/http"

	"github.com/nwverse/persona/server/internal/extwire"
)

// GET /api/v1/components lists the online peer components. The root owns the bus roster and presence; this file
// owns registration and the typed response record.

// ComponentDirectoryResponse is the reply to GET /api/v1/components: the online peer components.
type ComponentDirectoryResponse = componentDirectoryResponse

type componentDirectoryResponse struct {
	Components []extwire.ComponentDeclaration `json:"components"`
}

// ComponentRoutesDeps binds the component directory route to the hub root.
type ComponentRoutesDeps = componentRoutesDeps

type componentRoutesDeps struct {
	// Components returns the declarations of the currently online bus peers that offer a component.
	Components func() []extwire.ComponentDeclaration
}

// RegisterComponentRoutes mounts GET /api/v1/components on the protected app api mux, at the same call point in
// registerAPIRoutes as the old h.componentRoutes registrar.
func RegisterComponentRoutes(mux *http.ServeMux, d ComponentRoutesDeps) {
	mux.HandleFunc("GET /api/v1/components", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, ComponentDirectoryResponse{Components: d.Components()})
	})
}
