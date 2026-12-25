package httpauth

import (
	"net/http"
	"strings"
)

// FileRoutesDeps binds the machine file browser routes (directories, file read/download/
// thumb/convert/archive, stat/fs/find and the file mutations) to the hub root. The root supplies
// every collaborator as a narrow function port: the generic node-RPC proxy, the machine-bound
// read/archive/upload handlers and the file-edit registrar. Exported alias over the unexported
// record keeps the application layer at zero app-exported-record growth.
type FileRoutesDeps = fileRoutesDeps

type fileRoutesDeps struct {
	// Proxy forwards a GET query's typed params to the node through the root's callNode, including
	// the explicit backendGitTarget workspace routing.
	Proxy func(method string, params func(*http.Request) any) http.HandlerFunc
	// DownloadFile streams one file through the root's machine-bound download handler.
	DownloadFile http.HandlerFunc
	// FileThumb serves a thumbnail through the root handler.
	FileThumb http.HandlerFunc
	// FileConvert runs a server-side conversion through the root handler.
	FileConvert http.HandlerFunc
	// ArchiveList lists an archive's entries through the root handler.
	ArchiveList http.HandlerFunc
	// ArchiveEntry streams one archive entry through the root handler.
	ArchiveEntry http.HandlerFunc
	// ReadFile describes or reads one file through the root handler.
	ReadFile http.HandlerFunc
	// UploadFile accepts a raw file upload through the root handler.
	UploadFile http.HandlerFunc
	// FileEdit registers the body-decoding file mutation handlers for one operation.
	FileEdit func(op string) http.HandlerFunc
}

// RegisterFileRoutes mounts the twenty machine file routes on the protected app api mux, at the
// same point in registerAPIRoutes as the old h.fileRoutes registrar.
func RegisterFileRoutes(api *http.ServeMux, d FileRoutesDeps) {
	api.HandleFunc("GET /api/v1/machines/{mid}/dirs", d.Proxy("dirs.list", dirsListParams))
	api.HandleFunc("GET /api/v1/machines/{mid}/file/download", d.DownloadFile)
	api.HandleFunc("GET /api/v1/machines/{mid}/file/thumb", d.FileThumb)
	api.HandleFunc("GET /api/v1/machines/{mid}/file/convert", d.FileConvert)
	api.HandleFunc("GET /api/v1/machines/{mid}/file/archive", d.ArchiveList)
	api.HandleFunc("GET /api/v1/machines/{mid}/file/archive/entry", d.ArchiveEntry)
	// stream=1: a binary file comes back described (stream, revision), its bytes from file/download.
	api.HandleFunc("GET /api/v1/machines/{mid}/file", d.ReadFile)
	// Which of the paths a conversation mentions are there on the machine (?paths=a%0Ab or ?path=a&path=b, and cwd):
	// the phone links only those. detail=1: the file page's Info sheet (hub feature file_info).
	api.HandleFunc("GET /api/v1/machines/{mid}/stat", d.Proxy("fs.stat", fileStatParams))
	list := d.Proxy("fs.list", fsListParams)
	taskList := d.Proxy("fs.task.list", fsListParams)
	api.HandleFunc("GET /api/v1/machines/{mid}/fs", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("task_input") == "1" {
			taskList(w, r)
			return
		}
		list(w, r)
	})
	// #2438 files-find: every file under cwd (git-aware), for the web palette's file search. Read like /fs: full
	// credentials only (an answer-only device has no machines/{mid}/ route, answerReads does not match it).
	api.HandleFunc("GET /api/v1/machines/{mid}/fs/find", d.Proxy("fs.find", fsFindParams))
	api.HandleFunc("POST /api/v1/machines/{mid}/files", d.UploadFile)
	api.HandleFunc("POST /api/v1/machines/{mid}/files/rename", d.FileEdit("rename"))
	api.HandleFunc("POST /api/v1/machines/{mid}/files/move", d.FileEdit("move"))
	api.HandleFunc("POST /api/v1/machines/{mid}/files/trash", d.FileEdit("trash"))
	api.HandleFunc("POST /api/v1/machines/{mid}/files/restore", d.FileEdit("restore"))
	// #5828 / #5829: a new folder, a text file written (made, or replaced when it is still the version opened), a zip
	api.HandleFunc("POST /api/v1/machines/{mid}/files/mkdir", d.FileEdit("mkdir"))
	api.HandleFunc("POST /api/v1/machines/{mid}/files/write", d.FileEdit("write"))
	api.HandleFunc("POST /api/v1/machines/{mid}/files/zip", d.FileEdit("zip"))
	api.HandleFunc("POST /api/v1/machines/{mid}/files/copy", d.FileEdit("copy"))   // #5830: copy and duplicate
	api.HandleFunc("POST /api/v1/machines/{mid}/files/chmod", d.FileEdit("chmod")) // #5831: permissions
	// #6113: GET files/operations/{oid} is relayed through the device manager (devicewire.Routes).
}

// dirsListRequest is the node params for dirs.list. The key is always present, even when empty.
type dirsListRequest struct {
	Path string `json:"path"`
}

func dirsListParams(r *http.Request) any {
	return dirsListRequest{Path: r.URL.Query().Get("path")}
}

// fileStatRequest is the node params for fs.stat. Paths stays nil (JSON null) when the request
// carries no repeated path= value; the newline-separated paths query is appended to it.
type fileStatRequest struct {
	Cwd    string   `json:"cwd"`
	Detail bool     `json:"detail"`
	Paths  []string `json:"paths"`
}

func fileStatParams(r *http.Request) any {
	q := r.URL.Query()
	paths := q["path"]
	if s := q.Get("paths"); s != "" {
		paths = append(paths, strings.Split(s, "\n")...)
	}
	return fileStatRequest{
		Cwd:    q.Get("cwd"),
		Detail: q.Get("detail") == "1",
		Paths:  paths,
	}
}

// fsListRequest is the node params shared by fs.list and fs.task.list.
type fsListRequest struct {
	Cwd  string `json:"cwd"`
	Path string `json:"path"`
}

func fsListParams(r *http.Request) any {
	q := r.URL.Query()
	return fsListRequest{
		Cwd:  q.Get("cwd"),
		Path: q.Get("path"),
	}
}

// fsFindRequest is the node params for fs.find.
type fsFindRequest struct {
	Cwd   string `json:"cwd"`
	Limit int    `json:"limit"`
}

func fsFindParams(r *http.Request) any {
	q := r.URL.Query()
	return fsFindRequest{
		Cwd:   q.Get("cwd"),
		Limit: atoi(q.Get("limit")),
	}
}
