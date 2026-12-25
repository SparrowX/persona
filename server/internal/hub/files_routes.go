package hub

import (
	"net/http"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
)

// fileRoutes are a machine's files and folders, read and uploaded through its node. Registration
// and typed query parsing live in hub/httpauth behind FileRoutesDeps; the root keeps machine
// resolution, the node RPC and the machine-bound file handlers bound below.
func (h *Hub) fileRoutes(api *http.ServeMux) {
	httpauth.RegisterFileRoutes(api, httpauth.FileRoutesDeps{
		Proxy:        h.proxy,
		DownloadFile: h.withMachine(h.downloadFile),
		FileThumb:    h.withMachine(h.fileThumb),
		FileConvert:  h.withMachine(h.fileConvert),
		ArchiveList:  h.withMachine(h.archiveList),
		ArchiveEntry: h.withMachine(h.archiveEntry),
		ReadFile:     h.withMachine(h.readFile),
		UploadFile:   h.withMachine(h.uploadFile),
		FileEdit:     h.fileEdit,
	})
}
