package termhost

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/host"
)

// Lease is how long a controlled terminal stays held after the hub last renewed it. The hub sends
// terminal.keepalive every 20 s while the phone holds it.
const Lease = 75 * time.Second

// Size is the grid a terminal's programs see: columns and rows. Its fields are unexported so the
// package adds no exported-record surface; use Cols/Rows.
type Size struct {
	cols int
	rows int
}

// NewSize builds a grid size.
func NewSize(cols, rows int) Size { return Size{cols: cols, rows: rows} }

// Cols is the column count.
func (z Size) Cols() int { return z.cols }

// Rows is the row count.
func (z Size) Rows() int { return z.rows }

// Stream is one session's live terminal stream: either an observe at the pane's own size or a control at the
// driving app's grid. It owns the lease, the home size to restore and the handover/leaving edges; the Manager
// owns the loops and the frame gate. All fields are unexported: cross-package callers use the methods below.
type Stream struct {
	cancel context.CancelFunc
	output *OutputWatch // set at watch start, absent for peers without local output

	// The phone driving the terminal at its own size (nil: observing). Anything the hub sends about it renews the
	// lease; one that runs out lets the terminal go, in case the hub lost track of it.
	mu    sync.Mutex
	ctl   host.Control
	lease time.Time
	gap   time.Duration // persists when an observe opens a new epoch
	gate  *FrameGate
	// leaseFor is Lease when Control made the stream (0 for an observing one, which has no lease): controlLoop
	// outlives the call that started it, so neither it nor LeaseOver reads the package variable again.
	leaseFor time.Duration
	// home is the size the pane's programs saw before the first phone took it: what LetGo gives back.
	home Size
	// handover: the next control takes the pane straight over, so letting go gives no size back.
	handover bool
	// leaving: letting go has begun; frames after it (the resize back) are not the phone's to see.
	leaving bool
	// fit: the terminal is driven by fitting it to the app's size, not streamed (fitbook.go); set once, at start.
	fit *fit
}

// NewStream returns a stream with its cancellation and optional local output watch.
func NewStream(cancel context.CancelFunc, output *OutputWatch) *Stream {
	return &Stream{cancel: cancel, output: output}
}

// newLeasedStream returns a control stream with an explicit lease length (the node injects its mutable lease var so
// tests can shorten it).
func newLeasedStream(cancel context.CancelFunc, output *OutputWatch, home Size, gap, leaseFor time.Duration) *Stream {
	return &Stream{cancel: cancel, output: output, lease: time.Now(), leaseFor: leaseFor, home: home, gap: gap}
}

// CancelFunc returns the stream's cancellation function.
func (s *Stream) CancelFunc() context.CancelFunc { return s.cancel }

// Output returns the optional local output watch.
func (s *Stream) Output() *OutputWatch { return s.output }

// SetPace updates the pacing interval for the stream and its gate.
func (s *Stream) SetPace(gap time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gap = gap
	if s.gate != nil {
		s.gate.SetGap(s.gap)
	}
}

// setGate attaches the frame gate and applies the stream's current pace to it.
func (s *Stream) setGate(gate *FrameGate) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gate = gate
	if gate != nil {
		gate.SetGap(s.gap)
	}
}

// setControl records the live control handle.
func (s *Stream) setControl(c host.Control) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ctl = c
}

// control renews the lease and returns the control handle.
func (s *Stream) control() host.Control {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lease = time.Now()
	return s.ctl
}

// Driver is the control without renewing the lease: the frame path's, which is the pane's output, not the hub's
// (output that kept coming used to hold a control the hub had forgotten for good, #5450).
func (s *Stream) Driver() host.Control {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ctl
}

// leaseOver reports whether the lease ran out.
func (s *Stream) leaseOver() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return time.Since(s.lease) > s.leaseFor
}

// LeaseAge returns how long ago the lease was last renewed (tests and observability).
func (s *Stream) LeaseAge() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return time.Since(s.lease)
}

// leaseDuration returns the stream's lease length (for the control-loop ticker).
func (s *Stream) leaseDuration() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.leaseFor
}

// IsLeaving reports whether letting go has begun.
func (s *Stream) IsLeaving() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.leaving
}

// beginLetGo marks the stream leaving and returns the home size and whether the next control hands it over.
func (s *Stream) beginLetGo() (home Size, handover bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.leaving = true
	return s.home, s.handover
}

// takeHandover captures the live control and home size of a previous drive and marks it handed over. It returns
// yes only when the previous drive held a control: the next control then skips giving the size back in between.
func (s *Stream) takeHandover() (ctl host.Control, home Size, yes bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ctl = s.ctl
	if ctl != nil {
		s.handover = true
		home = s.home
		yes = true
	}
	return ctl, home, yes
}

// IsFit reports whether the stream is driven by a fit rather than a frame stream.
func (s *Stream) IsFit() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fit != nil
}

// letGo ends the control: at home (host.Releaser) unless it is handed over or herdr already ended it.
func (s *Stream) letGo(c host.Control) {
	home, handover := s.beginLetGo()
	select {
	case <-c.Done(): // taken over, the pane gone: whoever took it owns its size
		c.Close()
		return
	default:
	}
	if r, ok := c.(host.Releaser); ok && !handover {
		r.CloseAt(home.cols, home.rows)
		return
	}
	c.Close()
}

// paneHome is the size the pane's programs see before a phone takes it (host.Streamer's PaneSize: herdr's is the
// pane's terminal's, not its layout's). Zero when it does not say; letting go is then a plain release.
func paneHome(ctx context.Context, h host.Controller, pane host.PaneRef) Size {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if st, ok := h.(host.Streamer); ok {
		if c, r, err := st.PaneSize(ctx, pane); err == nil && c > 0 && r > 0 {
			return NewSize(c, r)
		}
	}
	return Size{}
}

// giveBack puts a pane released at a phone's size back to home: a control at home, let go at once (with no herdr
// client attached herdr keeps a released pane's last size; with one it lays the pane out at that client's). A slot
// someone else holds now is theirs, size and all: nothing is taken over.
func giveBack(ctlr host.Controller, pane host.PaneRef, home Size) {
	if home.cols <= 0 || home.rows <= 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := ctlr.Control(ctx, pane, home.cols, home.rows, false, func(host.Frame) {})
	if err != nil {
		return
	}
	c.Close()
	select {
	case <-c.Done():
	case <-ctx.Done():
	}
}
