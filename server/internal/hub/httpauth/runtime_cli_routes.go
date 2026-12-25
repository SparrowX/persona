package httpauth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"
)

// The runtime CLI over the hub (docs/operations/runtime-cli.md "Reaching a real device through the hub"): a DEBUG
// build of the app, started with the CLI over the hub turned on, lists phone_runtime_cli with its tools in
// register_phone. It is not one of the phone's tools: the app's screen holds mail, messages and health data, so it is
// never offered to an agent, only to POST /api/v1/phone/runtime-cli from a full device credential, and every call
// is logged without its arguments or its answer. The root owns the connected-phone selection and the bus tool call;
// this file owns registration, body validation, the typed request record, timeout clamping, the audit line and the
// status/body write.

// runtimeCLIMaxTimeout caps how long one command may run on the phone (a settle or wait asks for its own timeout).
const runtimeCLIMaxTimeout = 2 * time.Minute

type runtimeCLIRequest struct {
	Cmd     string          `json:"cmd"`
	Args    json.RawMessage `json:"args"`
	Timeout float64         `json:"timeout"`
}

// RuntimeCLIDeps binds the runtime CLI route to the hub root.
type RuntimeCLIDeps = runtimeCLIDeps

type runtimeCLIDeps struct {
	// FullDevice reports whether the request principal is a signed-in full device (roleFull).
	FullDevice func(r *http.Request) bool
	// Actor is the credential id the audit log records (an empty id becomes "pairing-token").
	Actor func(r *http.Request) string
	// Call runs the command on the selected phone and returns its HTTP status and JSON answer bytes.
	Call func(ctx context.Context, cmd string, args json.RawMessage, timeout time.Duration) (int, []byte)
	// Logf writes the hub audit line after the call.
	Logf func(format string, args ...any)
}

// RegisterRuntimeCLIRoutes mounts POST /api/v1/phone/runtime-cli on the protected app api mux, at the same point in
// registerAPIRoutes as the old h.runtimeCLIRoutes registrar.
func RegisterRuntimeCLIRoutes(mux *http.ServeMux, d RuntimeCLIDeps) {
	mux.HandleFunc("POST /api/v1/phone/runtime-cli", func(w http.ResponseWriter, r *http.Request) {
		RuntimeCLI(w, r, d)
	})
}

// RuntimeCLI is POST /api/v1/phone/runtime-cli {cmd, args, timeout (seconds)}: the command run by the phone's DEBUG
// app, its answer as the app gives it ({"ok": …, …}). 403 for any credential but a full one, 503 phone_offline when
// no phone offers the runtime CLI (it is not woken), 504 when it does not answer in time, 502 when the app says the
// call itself failed.
func RuntimeCLI(w http.ResponseWriter, r *http.Request, d RuntimeCLIDeps) {
	if !d.FullDevice(r) {
		writeErr(w, http.StatusForbidden, errors.New("only a full device credential can drive the app"))
		return
	}
	var req runtimeCLIRequest
	if err := decodeJSONBody(w, r, &req, 1<<20); err != nil || req.Cmd == "" {
		writeBodyErr(w, err, errors.New("want {cmd, args, timeout}"))
		return
	}
	if len(req.Args) == 0 || string(req.Args) == "null" {
		req.Args = json.RawMessage("{}")
	}
	timeout := runtimeCLIMaxTimeout
	if req.Timeout > 0 && time.Duration(req.Timeout*float64(time.Second)) < timeout {
		timeout = time.Duration(req.Timeout * float64(time.Second))
	}
	caller := d.Actor(r)
	if caller == "" {
		caller = "pairing-token"
	}
	started := time.Now()
	status, body := d.Call(r.Context(), req.Cmd, req.Args, timeout)
	// The audit line: when (the logger's time), what, who, how it went; never the arguments (text typed into the
	// app) or the answer (screenshots, what is on the screen).
	d.Logf("runtime-cli: cmd=%s device=%s status=%d %d ms", req.Cmd, caller, status, time.Since(started).Milliseconds())
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
