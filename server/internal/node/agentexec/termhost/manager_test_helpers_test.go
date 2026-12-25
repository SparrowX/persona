package termhost

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

type recordedTermEvent struct {
	Event     string
	SessionID string
	Epoch     string
	Seq       int
	Full      bool
	Cols      int
	Rows      int
	Data      string
	Error     string
	Control   bool
	Taken     bool
	TakenBack bool
	At        time.Time
}

type fakeTermControl struct {
	done      chan struct{}
	once      sync.Once
	onClose   func()
	onCloseAt func(cols, rows int)
	onResize  func(cols, rows int)
	err       error
}

func (c *fakeTermControl) Input(string) error               { return nil }
func (c *fakeTermControl) Scroll(int, bool, int, int) error { return nil }
func (c *fakeTermControl) Click(int, int) error             { return nil }
func (c *fakeTermControl) Done() <-chan struct{}            { return c.done }
func (c *fakeTermControl) Resize(cols, rows int) error {
	if c.onResize != nil {
		c.onResize(cols, rows)
	}
	return nil
}
func (c *fakeTermControl) Err() error {
	if c.err != nil {
		return c.err
	}
	return errors.New("closed")
}
func (c *fakeTermControl) Close() {
	c.once.Do(func() {
		if c.onClose != nil {
			c.onClose()
		}
		close(c.done)
	})
}
func (c *fakeTermControl) CloseAt(cols, rows int) {
	if c.onCloseAt != nil {
		c.onCloseAt(cols, rows)
	}
	c.Close()
}

// testTermDeps is an in-memory Deps implementation for node-free Manager white-box tests.
type testTermDeps struct {
	mu           sync.Mutex
	dir          string
	lease        time.Duration
	connCtx      context.Context
	hasPeer      bool
	hosts        []host.Host
	fitterByKind map[string]host.Fitter
	paneOf       map[string]string
	streamer     host.Streamer
	controller   host.Controller
	fitter       host.Fitter
	terms        map[string]*Stream
	outHub       OutputHub
	events       []recordedTermEvent
	onFrame      func(recordedTermEvent)
	onEnd        func(recordedTermEvent)
}

func newTestTermDeps(dir string) *testTermDeps {
	return &testTermDeps{
		dir:          dir,
		lease:        Lease,
		hasPeer:      true,
		fitterByKind: map[string]host.Fitter{},
		paneOf:       map[string]string{},
		terms:        map[string]*Stream{},
	}
}

func (d *testTermDeps) MachineID() string   { return "m1" }
func (d *testTermDeps) Dir() string         { return d.dir }
func (d *testTermDeps) Logf(string, ...any) {}
func (d *testTermDeps) LeaseDuration() time.Duration {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.lease > 0 {
		return d.lease
	}
	return Lease
}
func (d *testTermDeps) ConnContext(ctx context.Context) context.Context {
	d.mu.Lock()
	c := d.connCtx
	d.mu.Unlock()
	if c != nil {
		return c
	}
	return ctx
}
func (d *testTermDeps) TransportEpoch() (uint64, bool) { return 1, true }
func (d *testTermDeps) HasPeer() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.hasPeer
}
func (d *testTermDeps) NotifyTerminalFrame(raw []byte) {
	var p struct {
		SessionID string `json:"session_id"`
		Epoch     string `json:"epoch"`
		Seq       int    `json:"seq"`
		Full      bool   `json:"full"`
		Cols      int    `json:"cols"`
		Rows      int    `json:"rows"`
		Data      string `json:"data"`
	}
	_ = json.Unmarshal(raw, &p)
	ev := recordedTermEvent{
		Event:     FrameEvent,
		SessionID: p.SessionID,
		Epoch:     p.Epoch,
		Seq:       p.Seq,
		Full:      p.Full,
		Cols:      p.Cols,
		Rows:      p.Rows,
		Data:      p.Data,
		At:        time.Now(),
	}
	d.mu.Lock()
	d.events = append(d.events, ev)
	cb := d.onFrame
	d.mu.Unlock()
	if cb != nil {
		cb(ev)
	}
}
func (d *testTermDeps) NotifyTerminalEnd(id, why string, control, taken, takenBack bool) {
	ev := recordedTermEvent{
		Event:     "terminal.end",
		SessionID: id,
		Error:     why,
		Control:   control,
		Taken:     taken,
		TakenBack: takenBack,
		At:        time.Now(),
	}
	d.mu.Lock()
	d.events = append(d.events, ev)
	cb := d.onEnd
	d.mu.Unlock()
	if cb != nil {
		cb(ev)
	}
}
func (d *testTermDeps) HostsAll() []host.Host {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]host.Host(nil), d.hosts...)
}
func (d *testTermDeps) FitterForKind(kind string) host.Fitter {
	d.mu.Lock()
	defer d.mu.Unlock()
	if f := d.fitterByKind[kind]; f != nil {
		return f
	}
	return d.fitter
}
func (d *testTermDeps) TerminalPane(_ context.Context, id string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if p, ok := d.paneOf[id]; ok {
		return p, nil
	}
	return "", errors.New("pane not found")
}
func (d *testTermDeps) StreamerAt(pane string) (host.Streamer, host.PaneRef, error) {
	d.mu.Lock()
	st := d.streamer
	d.mu.Unlock()
	if st == nil {
		return nil, host.PaneRef{}, errors.New("no streamer")
	}
	return st, host.ParsePane(pane), nil
}
func (d *testTermDeps) ControllerAt(pane string) (host.Controller, host.PaneRef, error) {
	d.mu.Lock()
	c := d.controller
	d.mu.Unlock()
	if c == nil {
		return nil, host.PaneRef{}, errors.New("no controller")
	}
	return c, host.ParsePane(pane), nil
}
func (d *testTermDeps) FitterAt(pane string) (host.Fitter, host.PaneRef, error) {
	d.mu.Lock()
	f := d.fitter
	d.mu.Unlock()
	if f == nil {
		return nil, host.PaneRef{}, errors.New("no fitter")
	}
	return f, host.ParsePane(pane), nil
}
func (d *testTermDeps) IsAssistantSession(string) bool { return false }
func (d *testTermDeps) TermStreamOf(id string) *Stream {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.terms[id]
}
func (d *testTermDeps) SetTermStream(id string, s *Stream) {
	d.mu.Lock()
	old := d.terms[id]
	if s == nil {
		delete(d.terms, id)
	} else {
		d.terms[id] = s
	}
	d.mu.Unlock()
	if old != nil && old != s {
		d.StopTermStream(old)
	}
}
func (d *testTermDeps) RemoveTermStreamIfCurrent(id string, s *Stream) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.terms[id] == s {
		delete(d.terms, id)
		return true
	}
	return false
}
func (d *testTermDeps) StopTermStream(s *Stream) {
	if s == nil {
		return
	}
	d.outHub.RevokeWatch(s.Output())
	s.CancelFunc()()
}
func (d *testTermDeps) OutputHub() *OutputHub                   { return &d.outHub }
func (d *testTermDeps) AnyLiveOutput(string, uint64) bool       { return false }
func (d *testTermDeps) OutputPaused() bool                      { return false }
func (d *testTermDeps) AwaitStateLoaded(context.Context) error  { return nil }
func (d *testTermDeps) GuestCaller(net.Conn) bool               { return false }
func (d *testTermDeps) ClosedRuntimeWorkerCaller(net.Conn) bool { return false }
func (d *testTermDeps) ScrubB64(data string) string             { return data }
func (d *testTermDeps) ScrubFilter(raw []byte) []byte           { return raw }
func (d *testTermDeps) Marshal(v any) ([]byte, error)           { return json.Marshal(v) }

func (d *testTermDeps) Events() []recordedTermEvent {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]recordedTermEvent(nil), d.events...)
}

func b64Text(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
