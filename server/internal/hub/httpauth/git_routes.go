package httpauth

import (
	"net/http"
	"time"
)

// GitRoutesDeps binds the Git panel routes (repository reads and writes through the machine's
// node) to the hub root. The root supplies the generic node-RPC proxy, the body-forwarding
// proxies with their timeouts and the machine-bound review handler. Exported alias over the
// unexported record keeps the application layer at zero app-exported-record growth.
type GitRoutesDeps = gitRoutesDeps

type gitRoutesDeps struct {
	// Proxy forwards a GET query's typed params to the node through the root's callNode, including
	// the explicit backendGitTarget workspace routing.
	Proxy func(method string, params func(*http.Request) any) http.HandlerFunc
	// ProxyBody forwards a POST JSON body to the node with the default timeout.
	ProxyBody func(method string) http.HandlerFunc
	// ProxyBodyFor forwards a POST JSON body with an explicit timeout.
	ProxyBodyFor func(method string, timeout time.Duration) http.HandlerFunc
	// GitReview serves the scope-changed-file review through the root handler.
	GitReview http.HandlerFunc
}

// RegisterGitRoutes mounts the sixteen Git panel routes on the protected app api mux, at the
// same point in registerAPIRoutes as the old h.gitRoutes registrar.
func RegisterGitRoutes(api *http.ServeMux, d GitRoutesDeps) {
	api.HandleFunc("GET /api/v1/machines/{mid}/git/status", d.Proxy("git.status", gitCwdParams))
	api.HandleFunc("POST /api/v1/machines/{mid}/git/pull", d.ProxyBody("git.pull"))
	// One version of a file, written into the node's cache for comparing (docs/protocol/protocol.md "File preview").
	api.HandleFunc("GET /api/v1/machines/{mid}/git/blob", d.Proxy("git.blob", gitBlobParams))
	api.HandleFunc("GET /api/v1/machines/{mid}/git/diff", d.Proxy("git.diff", gitDiffParams))
	api.HandleFunc("GET /api/v1/machines/{mid}/git/show", d.Proxy("git.show", gitShowParams))
	// Every file a scope changed with its hunks, for the web's Review panel (gitreview.go, #151).
	api.HandleFunc("GET /api/v1/machines/{mid}/git/review", d.GitReview)
	api.HandleFunc("GET /api/v1/machines/{mid}/git/log", d.Proxy("git.log", gitLogParams))
	// The Git panel's writes and the branch's pull request (#6121, node gitwrite.go / gitpr.go): each one a click of
	// the user's that the client confirmed; a commit's hooks and a push may take a while.
	api.HandleFunc("GET /api/v1/machines/{mid}/git/branches", d.Proxy("git.branches", gitCwdParams))
	api.HandleFunc("GET /api/v1/machines/{mid}/git/pr", d.Proxy("git.pr", gitCwdParams))
	api.HandleFunc("POST /api/v1/machines/{mid}/git/stage", d.ProxyBody("git.stage"))
	api.HandleFunc("POST /api/v1/machines/{mid}/git/commit", d.ProxyBodyFor("git.commit", 5*time.Minute))
	api.HandleFunc("POST /api/v1/machines/{mid}/git/push", d.ProxyBodyFor("git.push", 3*time.Minute))
	api.HandleFunc("POST /api/v1/machines/{mid}/git/switch", d.ProxyBody("git.switch"))
	api.HandleFunc("POST /api/v1/machines/{mid}/git/stash", d.ProxyBody("git.stash"))
	api.HandleFunc("POST /api/v1/machines/{mid}/git/pr", d.ProxyBodyFor("git.pr_create", 2*time.Minute))
	api.HandleFunc("POST /api/v1/machines/{mid}/git/pr/merge", d.ProxyBodyFor("git.pr_merge", 3*time.Minute))
}

// gitCwdRequest is the node params for git.status, git.branches and the GET git.pr read. The
// cwd key is always present, even when empty.
type gitCwdRequest struct {
	Cwd string `json:"cwd"`
}

func gitCwdParams(r *http.Request) any {
	return gitCwdRequest{Cwd: r.URL.Query().Get("cwd")}
}

// gitBlobRequest is the node params for git.blob.
type gitBlobRequest struct {
	Cwd  string `json:"cwd"`
	Path string `json:"path"`
	Rev  string `json:"rev"`
}

func gitBlobParams(r *http.Request) any {
	q := r.URL.Query()
	return gitBlobRequest{
		Cwd:  q.Get("cwd"),
		Path: q.Get("path"),
		Rev:  q.Get("rev"),
	}
}

// gitDiffRequest is the node params for git.diff. Staged is always present, false unless staged=1.
type gitDiffRequest struct {
	Cwd    string `json:"cwd"`
	Path   string `json:"path"`
	Staged bool   `json:"staged"`
}

func gitDiffParams(r *http.Request) any {
	q := r.URL.Query()
	return gitDiffRequest{
		Cwd:    q.Get("cwd"),
		Path:   q.Get("path"),
		Staged: q.Get("staged") == "1",
	}
}

// gitShowRequest is the node params for git.show.
type gitShowRequest struct {
	Cwd  string `json:"cwd"`
	Hash string `json:"hash"`
}

func gitShowParams(r *http.Request) any {
	q := r.URL.Query()
	return gitShowRequest{
		Cwd:  q.Get("cwd"),
		Hash: q.Get("hash"),
	}
}

// gitLogRequest is the node params for git.log. Skip and Limit are integers parsed by the same
// digits-only helper the root proxy used.
type gitLogRequest struct {
	Cwd   string `json:"cwd"`
	Limit int    `json:"limit"`
	Skip  int    `json:"skip"`
}

func gitLogParams(r *http.Request) any {
	q := r.URL.Query()
	return gitLogRequest{
		Cwd:   q.Get("cwd"),
		Limit: atoi(q.Get("limit")),
		Skip:  atoi(q.Get("skip")),
	}
}
