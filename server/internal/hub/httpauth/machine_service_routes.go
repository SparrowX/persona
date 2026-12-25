package httpauth

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Machine user services (systemd/launchd) and Docker container management (#12353): bounded log viewing and
// confirmation-gated lifecycle actions. All routes require a full device credential; answer-only devices and
// extension tokens are refused before the node is contacted. The root keeps machine resolution and the node RPC;
// this file owns registration, query/body validation, the typed request record, response orchestration and the
// node refusal-code mapping.

const (
	machineServicesListTimeout   = 25 * time.Second
	machineServicesLogsTimeout   = 20 * time.Second
	machineServicesActionTimeout = 30 * time.Second
	machineServicesBodyLimit     = 8 * 1024
)

// RegisterMachineServiceRoutes mounts the three service routes on the protected app api mux, at the same point in
// registerAPIRoutes as the old h.machineServicesRoutes registrar.
func RegisterMachineServiceRoutes(mux *http.ServeMux, d MachineOpsDeps) {
	mux.HandleFunc("GET /api/v1/machines/{mid}/services", d.WithMachine(func(w http.ResponseWriter, r *http.Request, _ string, call MachineNodeCall) {
		MachineServicesList(w, r, d, call)
	}))
	mux.HandleFunc("GET /api/v1/machines/{mid}/services/logs", d.WithMachine(func(w http.ResponseWriter, r *http.Request, _ string, call MachineNodeCall) {
		MachineServicesLogs(w, r, d, call)
	}))
	mux.HandleFunc("POST /api/v1/machines/{mid}/services/action", d.WithMachine(func(w http.ResponseWriter, r *http.Request, _ string, call MachineNodeCall) {
		MachineServicesAction(w, r, d, call)
	}))
}

func requireFullForServices(w http.ResponseWriter, r *http.Request, d MachineOpsDeps) bool {
	if !d.FullDevice(r) {
		writeErr(w, http.StatusForbidden, errors.New("managing a computer's services requires a full device"))
		return false
	}
	return true
}

// ServiceRPCErrorHandler maps a node service RPC error to the route status/code; it returns false for an error the
// node-call layer handles generically. The root keeps the same name as a thin test seam.
func ServiceRPCErrorHandler(w http.ResponseWriter) func(error) bool {
	return func(err error) bool {
		var re *rpc.Error
		if !errors.As(err, &re) {
			return false
		}
		switch re.Code {
		case "bad_request":
			writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New(re.Message))
			return true
		case proto.CodeServiceProtected:
			writeErrCode(w, http.StatusForbidden, proto.CodeServiceProtected, errors.New(re.Message))
			return true
		}
		return false
	}
}

// MachineServicesList answers GET .../services for one resolved machine.
func MachineServicesList(w http.ResponseWriter, r *http.Request, d MachineOpsDeps, call MachineNodeCall) {
	if !requireFullForServices(w, r, d) {
		return
	}
	out, ok := call(w, r, proto.MethodMachineServices, proto.MachineServicesParams{},
		machineServicesListTimeout, "", nil, ServiceRPCErrorHandler(w))
	if !ok {
		return
	}
	writeRawJSON(w, out)
}

// MachineServicesLogs answers GET .../services/logs for one resolved machine.
func MachineServicesLogs(w http.ResponseWriter, r *http.Request, d MachineOpsDeps, call MachineNodeCall) {
	if !requireFullForServices(w, r, d) {
		return
	}
	q := r.URL.Query()
	kind := proto.ServiceKind(q.Get("kind"))
	id := proto.ServiceID(q.Get("id"))
	if err := proto.ValidateServiceID(kind, id); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	lines := proto.ServiceLogsDefaultLines
	if raw := q.Get("lines"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			writeErr(w, http.StatusBadRequest, errors.New("lines must be a positive integer"))
			return
		}
		lines = proto.ClampServiceLogLines(n)
	}
	params := proto.MachineServiceLogsParams{
		Kind:  kind,
		ID:    id,
		Lines: lines,
	}
	out, ok := call(w, r, proto.MethodMachineServiceLogs, params,
		machineServicesLogsTimeout, "", nil, ServiceRPCErrorHandler(w))
	if !ok {
		return
	}
	writeRawJSON(w, out)
}

// MachineServicesAction answers POST .../services/action for one resolved machine.
func MachineServicesAction(w http.ResponseWriter, r *http.Request, d MachineOpsDeps, call MachineNodeCall) {
	if !requireFullForServices(w, r, d) {
		return
	}
	var req proto.MachineServiceActionParams
	if err := decodeJSONBody(w, r, &req, machineServicesBodyLimit); err != nil {
		writeBodyErr(w, err, errors.New("invalid request body"))
		return
	}
	if err := proto.ValidateServiceID(req.Kind, req.ID); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if err := proto.ValidateServiceAction(req.Action); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if !req.Confirmed {
		writeErr(w, http.StatusBadRequest, errors.New("explicit confirmation is required"))
		return
	}
	out, ok := call(w, r, proto.MethodMachineServiceAction, req,
		machineServicesActionTimeout, "", nil, ServiceRPCErrorHandler(w))
	if !ok {
		return
	}
	writeRawJSON(w, out)
}
