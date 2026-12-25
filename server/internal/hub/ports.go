package hub

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/streams"
)

// Forwarding a machine's port to the apps (docs/operations/ports.md "Forwarding"): the app listens on the phone's loopback and opens
// one WebSocket here for each TCP connection the in-app browser makes; the hub carries its bytes as a stream on the
// connection it already has to the node (streams.Mux), and the node connects to the port on its own addresses. Bytes
// pass untouched, so the page, its WebSocket (HMR), redirects and cookies work as they do on the machine itself.
//
// Only ports one of the machine's agents listens on (Session.Ports) or that the user opened in the app (POST …/open,
// remembered for portOpenedFor) can be connected to, with a full device token: this is not a way into anything
// else on the network, nor a way to reach other ports on the machine.

const (
	portOpenedFor = 24 * time.Hour
	// maxPortStreams per machine: a page opens a handful of connections; far more is something else.
	maxPortStreams = 64
)

type portOpens struct {
	mu sync.Mutex
	m  map[string]time.Time // "mid:port" -> when the user opened it
}

func (o *portOpens) note(mid string, port int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.m == nil {
		o.m = map[string]time.Time{}
	}
	for k, at := range o.m {
		if time.Since(at) > portOpenedFor {
			delete(o.m, k)
		}
	}
	o.m[mid+":"+strconv.Itoa(port)] = time.Now()
}

func (o *portOpens) has(mid string, port int) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	at, ok := o.m[mid+":"+strconv.Itoa(port)]
	return ok && time.Since(at) < portOpenedFor
}

// streamIDs names the hub's streams to nodes (forwarded ports "p", previews "v"). A node's Mux belongs to its
// connection with the manager and outlives a hub restart, and it refuses for a while an id it heard closed before
// it opened (streams.Mux.Open): so the ids carry a token of this hub process and are never used twice.
type streamIDs struct {
	token string
	seq   atomic.Int64
}

func newStreamIDs() *streamIDs { return &streamIDs{token: randomHex(6)} }

// next is a new id starting with kind.
func (s *streamIDs) next(kind string) string {
	return kind + s.token + "-" + strconv.FormatInt(s.seq.Add(1), 10)
}

var hubStreamIDs = newStreamIDs()

// portRoutes mounts the port and live-screen routes in httpauth at the same register point in
// registerAPIRoutes as before; the root keeps the machine registry, allowance and stream bridge.
func (h *Hub) portRoutes(api *http.ServeMux) {
	httpauth.RegisterMachinePortRoutes(api, h.machinePortDeps())
}

// probe asks the node whether port listens and its page's title. Nothing is opened. The HTTP
// validation and error mapping live in httpauth; this is the node call.
func (m *Machine) probe(ctx context.Context, port int) (httpauth.PortProbe, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var res httpauth.PortProbe
	err := m.call(ctx, "port.probe", httpauth.PortProbeParams{Port: port}, &res)
	return res, err
}

// screenPort is macOS's Screen Sharing (VNC): the live screen of a Mac the plugin cua is on for
// (docs/extensions/computer-use.md "Live view").
const screenPort = 5900

// screenPortOf is the port of m's live screen: its Linux or Windows desktop's VNC port as its node reported it
// (configurable there, 5900 by default), else macOS's Screen Sharing's.
func (h *Hub) screenPortOf(m *Machine) int {
	if d := h.desktopOf(m); d != nil && d.VNC && d.Port > 0 && d.Port <= 65535 {
		return d.Port
	}
	return screenPort
}

// portAllowed: an agent on the machine listens on port, or the user opened it, or it is the screen of a Mac the
// plugin cua or ego is on for (ego's first-run setup is done over it, #1507). An agent is any row of the manager's
// list, an archived one too: told apart from the list (Machine.archived, #6836) it allows what it allowed in it.
func (h *Hub) portAllowed(m *Machine, port int) bool {
	if port == h.screenPortOf(m) && h.screenAllowed(m) { // the manager's report: cua or ego is on, or its Linux or Windows VNC answers
		return true
	}
	list, archived := m.keptWhole()
	return listensOn(list, port) || listensOn(archived, port) || h.ports.has(m.cfg.ID, port)
}

// listensOn reports whether a session of list listens on port.
func listensOn(list []proto.Session, port int) bool {
	for i := range list { // by index: a range value copies every (large) session it passes
		for _, p := range list[i].Ports {
			if p.Port == port {
				return true
			}
		}
	}
	return false
}

// connectPort is the white-box seam ports_test.go calls through withMachine.
func (h *Hub) connectPort(w http.ResponseWriter, r *http.Request, m *Machine) {
	httpauth.MachinePortConnect(w, r, h.machinePortDeps(), h.machinePort(m))
}

type portDialCaller func(context.Context, string, any, any) error

func (call portDialCaller) Call(ctx context.Context, method string, params, out any) error {
	return call(ctx, method, params, out)
}

// dialPortStream dials an already registered stream and starts pumping a TCP endpoint if supplied.
// A WebSocket caller supplies nil and starts its own pump after upgrading.
func (m *Machine) dialPortStream(ctx context.Context, mux *streams.Mux, dial devicewire.PortDial, tcp streams.HalfCloseConn) (devicewire.PortDialReply, error) {
	dial.StreamVersion = 0
	if tcp != nil {
		dial.StreamVersion = devicewire.PortStreamHalfCloseV1
	}
	res, err := buswire.Call(ctx, portDialCaller(m.call), devicewire.PortDialMethod, dial)
	if err != nil {
		if tcp != nil {
			_ = tcp.Close()
		}
		mux.Abort(dial.ID, err)
		return res, err
	}
	if tcp != nil {
		if res.StreamVersion == devicewire.PortStreamHalfCloseV1 {
			mux.StartHalfClose(dial.ID, tcp, false)
		} else {
			mux.Start(dial.ID, tcp)
		}
	}
	return res, nil
}

// screenLinkSubprotocol is the WebSocket subprotocol a phone offers to carry the live screen as a screen session
// (#6398; the node's internal/modules/screen-share/screenlink, whose Subprotocol it equals). The hub only passes it on: it never reads the
// session's framing.
const screenLinkSubprotocol = "persona-screen-link.1"

// offersScreenLink reports whether the request offered the screen-link subprotocol, and the hub is not configured
// (hub.json screen_link_off) to pass it on. Any other client (the web's noVNC, an app before it) asks for nothing and
// gets the raw stream, as before.
func (h *Hub) offersScreenLink(r *http.Request) bool {
	if h.cfg.ScreenLinkOff {
		return false
	}
	for _, v := range r.Header.Values("Sec-WebSocket-Protocol") {
		for _, p := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(p), screenLinkSubprotocol) {
				return true
			}
		}
	}
	return false
}

// bridgeStream upgrades the request to a binary WebSocket and pumps it against stream `id` on `mux` until it ends.
// The stream must already be Open on the mux and dialed on the node. Shared by the port relay and the live-screen
// video relay (#3954). noVNC may ask for the "binary" subprotocol (its frames are binary either way). link: the node
// answered with a screen session (#6398), so the phone's screenLinkSubprotocol is selected and it reads the session's
// framing; otherwise only "binary" can be, and the phone reads the raw stream.
func (h *Hub) bridgeStream(w http.ResponseWriter, r *http.Request, mux *streams.Mux, id string, link bool) {
	protocols := []string{"binary"}
	if link {
		protocols = []string{screenLinkSubprotocol}
	}
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true, Subprotocols: protocols})
	if err != nil {
		mux.Abort(id, err)
		return
	}
	c.SetReadLimit(1 << 20)
	// The handler holds the request (its context is the connection's) until the stream ends.
	ctx, done := context.WithCancel(r.Context())
	defer done()
	conn := &endConn{Conn: websocket.NetConn(ctx, c, websocket.MessageBinary), end: done}
	defer conn.Close()
	mux.Start(id, conn)
	<-ctx.Done()
	if err := r.Context().Err(); err != nil {
		_ = c.CloseNow()
		// A stream waiting for acknowledgements cannot notice the closed connection itself.
		mux.Abort(id, err)
	}
}

// endConn calls end when it is closed (the stream finished with it).
type endConn struct {
	net.Conn
	end  func()
	once sync.Once
}

func (c *endConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(c.end)
	return err
}

// portStreams is the stream Mux of the machine's connection now; nil while it is offline.
func (m *Machine) portStreams() *streams.Mux {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.online {
		return nil
	}
	return m.streams
}

// machinePortDeps adapts the port and live-screen routes in httpauth to the root's machine registry,
// relay tracking, stream ids and node/stream bridges.
func (h *Hub) machinePortDeps() httpauth.MachinePortDeps {
	return httpauth.MachinePortDeps{
		WithMachine: func(fn func(http.ResponseWriter, *http.Request, httpauth.MachinePort)) http.HandlerFunc {
			return h.withMachine(func(w http.ResponseWriter, r *http.Request, m *Machine) {
				fn(w, r, h.machinePort(m))
			})
		},
		FullDevice: func(r *http.Request) bool {
			return principalOf(r.Context()).Role == roleFull
		},
		CallErr:          callErr,
		TrackRelayed:     h.trackRelayed,
		StreamID:         hubStreamIDs.next,
		MaxStreams:       maxPortStreams,
		ScreenPort:       screenPort,
		ScreenKeepAwake:  func() bool { return h.extReport().ScreenKeepAwake },
		OffersScreenLink: h.offersScreenLink,
		Bridge:           h.bridgeStream,
	}
}

// machinePort boxes one resolved machine for the route handlers in httpauth.
func (h *Hub) machinePort(m *Machine) httpauth.MachinePort {
	return httpauth.MachinePort{
		Streams: func() (*streams.Mux, error) {
			if mux := m.portStreams(); mux != nil {
				return mux, nil
			}
			return nil, fmt.Errorf("%s: %w", m.name(), errOffline)
		},
		Probe:         m.probe,
		NoteOpened:    func(port int) { h.ports.note(m.cfg.ID, port) },
		Allowed:       func(port int) bool { return h.portAllowed(m, port) },
		ScreenAllowed: func() bool { return h.screenAllowed(m) },
		ScreenX264: func() bool {
			c, _, _ := h.extrasOf(m)
			return c != nil && c.ScreenX264
		},
		DialPort: func(ctx context.Context, mux *streams.Mux, dial devicewire.PortDial) (devicewire.PortDialReply, error) {
			return m.dialPortStream(ctx, mux, dial, nil)
		},
		DialScreen: func(ctx context.Context, params httpauth.ScreenDialParams) (int, error) {
			var res struct {
				Link int `json:"link"`
			}
			err := m.call(ctx, "screen.dial", params, &res)
			return res.Link, err
		},
	}
}
