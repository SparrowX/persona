package hub

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
)

// gitRoutes are the Git panel's reads and writes on a machine's repositories, through its node.
// Registration and typed query parsing live in hub/httpauth behind GitRoutesDeps; the root keeps
// machine resolution, the node RPC, the body proxies with their timeouts and the review handler.
func (h *Hub) gitRoutes(api *http.ServeMux) {
	httpauth.RegisterGitRoutes(api, httpauth.GitRoutesDeps{
		Proxy:     h.proxy,
		ProxyBody: h.proxyBody,
		ProxyBodyFor: func(method string, timeout time.Duration) http.HandlerFunc {
			return h.proxyBodyFor(method, timeout)
		},
		GitReview: h.withMachine(h.gitReview),
	})
}

// backendGitTarget routes an explicit repository selection through a distinct RPC.
// Older nodes reject it even when the client has also supplied a legacy cwd.
func backendGitTarget(r *http.Request, method string, params any) (string, any, error) {
	fields, isMap := params.(map[string]any)
	var workspace, repo any
	if r.Method == http.MethodGet {
		q := r.URL.Query()
		if !q.Has("backend_workspace_id") {
			return method, params, nil
		}
		workspace, repo = q.Get("backend_workspace_id"), q.Get("repo_id")
	} else if isMap {
		var w bool
		workspace, w = fields["backend_workspace_id"]
		repo = fields["repo_id"]
		if !w {
			return method, params, nil
		}
	} else {
		return method, params, nil
	}
	ws, wok := workspace.(string)
	id, rok := repo.(string)
	if !wok || !rok || ws == "" || id == "" {
		return "", nil, errors.New("backend_workspace_id and repo_id are required together")
	}
	if !isMap {
		raw, err := json.Marshal(params)
		if err != nil {
			return "", nil, err
		}
		if err = json.Unmarshal(raw, &fields); err != nil {
			return "", nil, err
		}
	}
	fields["backend_workspace_id"], fields["repo_id"] = ws, id
	return "git.backend." + strings.TrimPrefix(method, "git."), fields, nil
}
