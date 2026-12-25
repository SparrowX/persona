package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// machineFileRoutes registers human-only machine file browser endpoints (Phase 6A read-only +
// Phase 6B write/upload). The routes, validation and transfer orchestration live in
// hub/httpauth behind MachineFilesDeps; the root keeps machine resolution, the node RPC and the
// node-outdated/RPC error mapping below.
func (h *Hub) machineFileRoutes(api *http.ServeMux) {
	httpauth.RegisterMachineFileRoutes(api, h.machineFileDeps())
}

func (h *Hub) machineFileDeps() httpauth.MachineFilesDeps {
	return httpauth.MachineFilesDeps{
		WithMachine: func(fn func(http.ResponseWriter, *http.Request, httpauth.MachineFiles)) http.HandlerFunc {
			return h.withMachine(func(w http.ResponseWriter, r *http.Request, m *Machine) {
				fn(w, r, h.machineFilePort(m))
			})
		},
		CallErr: h.machineFileCallErr,
		WriteLimit: func(w http.ResponseWriter, status int, code, msg string, limit int64) {
			writeCode(w, status, code, msg, map[string]any{"limit": limit})
		},
		NodeAway: nodeAway,
		Logf:     h.logf,
	}
}

// machineFilePort boxes one resolved machine for the httpauth file routes.
func (h *Hub) machineFilePort(m *Machine) httpauth.MachineFiles {
	return httpauth.MachineFiles{
		ID: m.cfg.ID,
		Call: func(ctx context.Context, method string, params any, out any) error {
			return m.call(ctx, method, params, out)
		},
		Await: func(ctx context.Context, pause time.Duration, until time.Time) bool {
			return awaitMachine(ctx, m, pause, until)
		},
	}
}

// machineFileCallErr maps the file routes' node RPC failures to the same HTTP statuses and code
// bodies as before the routes moved to httpauth, including the node's structured re.Data extras.
func (h *Hub) machineFileCallErr(w http.ResponseWriter, r *http.Request, err error) {
	if h.nodeOutdated(w, r, err, "hub-download.outdated_file", nil) {
		return
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		var extra map[string]any
		if len(re.Data) > 0 {
			_ = json.Unmarshal(re.Data, &extra)
		}
		switch re.Code {
		case proto.CodeMachineFileBoundary:
			writeCode(w, http.StatusForbidden, proto.CodeMachineFileBoundary, re.Message, extra)
			return
		case proto.CodeMachineFileBinary:
			writeCode(w, http.StatusUnsupportedMediaType, proto.CodeMachineFileBinary, re.Message, extra)
			return
		case proto.CodeFileChanged:
			writeCode(w, http.StatusConflict, proto.CodeFileChanged, re.Message, extra)
			return
		case proto.CodeExists:
			writeCode(w, http.StatusConflict, proto.CodeExists, re.Message, extra)
			return
		case proto.CodeMachineFileNotEmpty:
			writeCode(w, http.StatusConflict, proto.CodeMachineFileNotEmpty, re.Message, extra)
			return
		case proto.CodeMachineFileSensitiveConfirm:
			writeCode(w, http.StatusPreconditionFailed, proto.CodeMachineFileSensitiveConfirm, re.Message, extra)
			return
		case proto.CodeNotFound:
			writeCode(w, http.StatusNotFound, proto.CodeNotFound, re.Message, extra)
			return
		case proto.CodeTooLarge:
			writeCode(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge, re.Message, extra)
			return
		}
	}
	callErr(w, r, err)
}
