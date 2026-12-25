package httpauth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/streams"
)

// Machine port forwarding and the live-screen video relay (docs/operations/ports.md "Forwarding").
// The root keeps machine resolution, the port-open table, port allowance, node RPC and the stream
// tunnel bridge; this file owns registration, path validation, the typed records, response
// orchestration and the node refusal-code mapping.

// PortProbe is the node's answer to port.probe for one machine.
type PortProbe = portProbe

type portProbe struct {
	Port      int    `json:"port"`
	Listening bool   `json:"listening"`
	HTTP      bool   `json:"http"`
	Title     string `json:"title,omitempty"`
}

// portProbeParams is the port.probe request: exactly the port asked about.
type PortProbeParams = portProbeParams

type portProbeParams struct {
	Port int `json:"port"`
}

// ScreenDialParams is the screen.dial request. The fields stay in the map's original
// alphabetical key order and omitempty presence so the node sees the same JSON bytes.
type ScreenDialParams = screenDialParams

type screenDialParams struct {
	Attach    bool   `json:"attach,omitempty"`
	ID        string `json:"id"`
	KeepAwake bool   `json:"keep_awake,omitempty"`
	Link      bool   `json:"link,omitempty"`
	Pair      string `json:"pair"`
	X264      bool   `json:"x264,omitempty"`
}

// MachinePort is the root adapter for one resolved machine for the port and screen routes.
type MachinePort = machinePort

type machinePort struct {
	// Streams returns the machine's live stream mux, or the same offline error the root used.
	Streams func() (*streams.Mux, error)
	// Probe asks the node whether port listens and returns its page title.
	Probe func(ctx context.Context, port int) (PortProbe, error)
	// NoteOpened remembers a port the user opened in the app for portAllowed.
	NoteOpened func(port int)
	// Allowed reports whether an agent listens on port, the user opened it, or it is the screen.
	Allowed func(port int) bool
	// ScreenAllowed reports whether cua/ego is on for the machine's screen.
	ScreenAllowed func() bool
	// ScreenX264 reports whether the node's own ffmpeg may encode the screen (#8859).
	ScreenX264 func() bool
	// DialPort opens the node-side port stream on an already registered mux id.
	DialPort func(ctx context.Context, mux *streams.Mux, dial devicewire.PortDial) (devicewire.PortDialReply, error)
	// DialScreen calls screen.dial and returns the node's screen-session link flag.
	DialScreen func(ctx context.Context, params ScreenDialParams) (int, error)
}

// MachinePortDeps binds the port and live-screen routes to the hub root.
type MachinePortDeps = machinePortDeps

type machinePortDeps struct {
	// WithMachine resolves {mid} through the root's unknown-machine, deleted-conversation and
	// response-writer preparation, then hands the route the machine-bound adapter.
	WithMachine func(fn func(w http.ResponseWriter, r *http.Request, machine MachinePort)) http.HandlerFunc
	// FullDevice reports whether the principal is a signed-in full device (roleFull).
	FullDevice func(r *http.Request) bool
	// CallErr maps a node/RPC failure through the root's shared error mapping (including 499).
	CallErr func(w http.ResponseWriter, r *http.Request, err error)
	// TrackRelayed swaps in the credential-revocation-cancellable child context for the relay.
	TrackRelayed func(r *http.Request) (*http.Request, func())
	// StreamID mints a hub-wide stream id with the given kind prefix ("p" ports, "v" screen).
	StreamID func(kind string) string
	// MaxStreams is the per-machine port/screen stream ceiling.
	MaxStreams int
	// ScreenPort is the fixed macOS Screen Sharing port the root applies screen dial options to.
	ScreenPort int
	// ScreenKeepAwake reports whether someone is watching and the Mac must stay awake.
	ScreenKeepAwake func() bool
	// OffersScreenLink reports whether the request offered the screen-link subprotocol.
	OffersScreenLink func(r *http.Request) bool
	// Bridge upgrades the request and pumps it against the opened stream on mux.
	Bridge func(w http.ResponseWriter, r *http.Request, mux *streams.Mux, id string, link bool)
}

// RegisterMachinePortRoutes mounts the four port and live-screen routes on the protected app api
// mux, at the same point in registerAPIRoutes as the old h.portRoutes registrar.
func RegisterMachinePortRoutes(mux *http.ServeMux, d MachinePortDeps) {
	mux.HandleFunc("GET /api/v1/machines/{mid}/ports/{port}", d.WithMachine(func(w http.ResponseWriter, r *http.Request, m MachinePort) {
		MachinePortProbe(w, r, d, m)
	}))
	mux.HandleFunc("POST /api/v1/machines/{mid}/ports/{port}/open", d.WithMachine(func(w http.ResponseWriter, r *http.Request, m MachinePort) {
		MachinePortOpen(w, r, d, m)
	}))
	mux.HandleFunc("GET /api/v1/machines/{mid}/ports/{port}/connect", d.WithMachine(func(w http.ResponseWriter, r *http.Request, m MachinePort) {
		MachinePortConnect(w, r, d, m)
	}))
	mux.HandleFunc("GET /api/v1/machines/{mid}/screen/video/connect", d.WithMachine(func(w http.ResponseWriter, r *http.Request, m MachinePort) {
		MachineScreenVideoConnect(w, r, d, m) // #3954
	}))
}

func pathPort(r *http.Request) (int, error) {
	p, err := strconv.Atoi(r.PathValue("port"))
	if err != nil || p <= 0 || p > 65535 {
		return 0, errors.New("bad port")
	}
	return p, nil
}

// MachinePortProbe answers GET …/ports/{port}: whether something listens there, and its page's
// title. Nothing is opened.
func MachinePortProbe(w http.ResponseWriter, r *http.Request, d MachinePortDeps, m MachinePort) {
	port, err := pathPort(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	res, err := m.Probe(r.Context(), port)
	if err != nil {
		d.CallErr(w, r, err)
		return
	}
	writeJSON(w, res)
}

// MachinePortOpen answers POST …/ports/{port}/open: the user tapped a link to a port no agent is
// known to listen on (a server they started themselves). If something answers there, it may be
// connected to from now on.
func MachinePortOpen(w http.ResponseWriter, r *http.Request, d MachinePortDeps, m MachinePort) {
	port, err := pathPort(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	res, err := m.Probe(r.Context(), port)
	if err != nil {
		d.CallErr(w, r, err)
		return
	}
	if !res.Listening {
		writeErr(w, http.StatusNotFound, fmt.Errorf("nothing is listening on port %d", port))
		return
	}
	m.NoteOpened(port)
	writeJSON(w, res)
}

// MachinePortConnect answers GET …/ports/{port}/connect: a WebSocket whose binary messages are one
// TCP connection's bytes to the port on the machine. It is refused before the upgrade (403 not
// allowed, 404 nothing listening).
func MachinePortConnect(w http.ResponseWriter, r *http.Request, d MachinePortDeps, m MachinePort) {
	port, err := pathPort(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	if !d.FullDevice(r) {
		writeErr(w, http.StatusForbidden, errors.New("this device cannot open ports"))
		return
	}
	if !m.Allowed(port) {
		writeErr(w, http.StatusForbidden, fmt.Errorf("port %d is not an agent's and was not opened", port))
		return
	}
	mux, err := m.Streams()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	if mux.Len() >= d.MaxStreams {
		writeErr(w, http.StatusTooManyRequests, errors.New("too many connections to this machine's ports"))
		return
	}
	// clientReq is the caller's original request context, before trackRelayed swaps in a child context that
	// credential revocation can cancel. The 499 client-close decision must use the original context so a revoked
	// relay is reported as a server-side 502, not a client disconnect (#19729 review r4).
	clientReq := r
	r, untrack := d.TrackRelayed(r)
	defer untrack()
	if err := r.Context().Err(); err != nil {
		d.CallErr(w, clientReq, err)
		return
	}
	id := d.StreamID("p")
	if err := mux.Open(id); err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	dctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	dial := devicewire.PortDial{ID: id, Port: port}
	if port == d.ScreenPort && d.ScreenKeepAwake() {
		dial.KeepAwake = true
	}
	if port == d.ScreenPort {
		if pair := r.URL.Query().Get("pair"); pair != "" {
			dial.Pair = pair
			dial.Link = d.OffersScreenLink(r)
			dial.Attach = dial.Link && r.URL.Query().Get("attach") == "1"
		}
	}
	res, err := m.DialPort(dctx, mux, dial)
	cancel()
	if err != nil {
		var re *rpc.Error
		if errors.As(err, &re) && re.Code == "port_gone" {
			writeErr(w, http.StatusNotFound, err)
			return
		}
		if errors.As(err, &re) && re.Code == "session_gone" {
			writeErr(w, http.StatusGone, err) // the phone starts the screen over
			return
		}
		d.CallErr(w, clientReq, err)
		return
	}
	d.Bridge(w, r, mux, id, dial.Link && res.Link == 1)
}

// MachineScreenVideoConnect is GET …/screen/video/connect?pair=…: a binary WebSocket carrying the
// live-screen hardware video channel (#3954).
func MachineScreenVideoConnect(w http.ResponseWriter, r *http.Request, d MachinePortDeps, m MachinePort) {
	if !d.FullDevice(r) {
		writeErr(w, http.StatusForbidden, errors.New("this device cannot open the screen"))
		return
	}
	if !m.ScreenAllowed() {
		writeErr(w, http.StatusForbidden, errors.New("this machine's screen is not shared"))
		return
	}
	pair := r.URL.Query().Get("pair")
	if pair == "" {
		writeErr(w, http.StatusBadRequest, errors.New("a pair is required"))
		return
	}
	mux, err := m.Streams()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	if mux.Len() >= d.MaxStreams {
		writeErr(w, http.StatusTooManyRequests, errors.New("too many connections to this machine"))
		return
	}
	// Keep the original caller request for the 499 decision: trackRelayed's child context is cancelled on credential
	// revocation, which is a server-side relay end, not a client disconnect (#19729 review r4).
	clientReq := r
	r, untrack := d.TrackRelayed(r)
	defer untrack()
	if err := r.Context().Err(); err != nil {
		d.CallErr(w, clientReq, err)
		return
	}
	id := d.StreamID("v")
	if err := mux.Open(id); err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	dctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	params := screenDialParams{ID: id, Pair: pair}
	if d.ScreenKeepAwake() {
		params.KeepAwake = true // someone is watching: the Mac stays awake until this closes (node/awake.go)
	}
	if m.ScreenX264() {
		params.X264 = true // the user's own ffmpeg may encode, on a direct LAN route (#8859, modules/screen-share/nodescreen/screenx264.go)
	}
	if d.OffersScreenLink(r) { // the video joins the pair's screen session (#6398)
		params.Link = true
		if r.URL.Query().Get("attach") == "1" {
			params.Attach = true
		}
	}
	link := params.Link
	linkReply, err := m.DialScreen(dctx, params)
	cancel()
	if err != nil {
		mux.Abort(id, err)
		var re *rpc.Error
		if errors.As(err, &re) {
			if status := screenRefusalStatus(re.Code); status != 0 {
				if r.URL.Query().Get("refusals") == "close" {
					refuseByClose(w, r, status, re.Code)
					return
				}
				writeErr(w, status, err) // the client falls back to RFB
				return
			}
		}
		d.CallErr(w, clientReq, err)
		return
	}
	d.Bridge(w, r, mux, id, link && linkReply == 1)
}

// screenRefusalStatus is the HTTP status for a node's screen.dial refusal, 0 for any other error.
func screenRefusalStatus(code string) int {
	switch code {
	case "not_signed_in":
		return http.StatusForbidden
	case "session_gone":
		return http.StatusGone
	case "busy":
		return http.StatusTooManyRequests
	case "video_unavailable":
		return http.StatusServiceUnavailable
	}
	return 0
}

// refuseByClose answers a refused dial for a browser: the WebSocket opens and closes at once with
// 4000 + status and the node's code as the reason (an application close code, which a page's
// onclose can read).
func refuseByClose(w http.ResponseWriter, r *http.Request, status int, code string) {
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true, Subprotocols: []string{"binary"}})
	if err != nil {
		return // Accept has answered the request itself
	}
	_ = c.Close(websocket.StatusCode(4000+status), code)
}
