package socketflow

import "sync"

const (
	// DefaultTerminalFrames bounds buffered terminal messages per connection.
	DefaultTerminalFrames = 64
	// DefaultTerminalBytes bounds their encoded payload bytes. One oversized
	// frame is admitted to an empty queue so existing large screens still work.
	DefaultTerminalBytes = 4 << 20
)

const (
	FrameAdmitted = iota
	FrameRejected // the view or connection is already closed
	FrameOverflow // this view alone must be ended and resynchronized
)

type terminalFrame struct {
	view string
	data []byte
}

// TerminalQueue is a per-connection, bounded, multi-view terminal data lane.
// Overflow purges only the offending view and remembers to reject its later
// frames until Open explicitly starts that view again.
type TerminalQueue struct {
	mu        sync.Mutex
	frames    []terminalFrame
	views     map[string]bool
	ready     chan struct{}
	counters  *Counters
	maxFrames int
	maxBytes  int
	bytes     int
	closed    bool
}

// NewTerminalQueue builds a terminal lane with explicit bounds.
func NewTerminalQueue(maxFrames, maxBytes int, counters *Counters) *TerminalQueue {
	if maxFrames <= 0 {
		maxFrames = DefaultTerminalFrames
	}
	if maxBytes <= 0 {
		maxBytes = DefaultTerminalBytes
	}
	return &TerminalQueue{views: map[string]bool{}, ready: make(chan struct{}, 1), counters: counters, maxFrames: maxFrames, maxBytes: maxBytes}
}

// Open starts or restarts a view. Any data left by its previous generation is
// discarded before the caller queues a whole-frame replay.
func (q *TerminalQueue) Open(view string) {
	if q == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return
	}
	q.purgeLocked(view)
	q.views[view] = true
}

// CloseView forgets a view and releases all of its queued data.
func (q *TerminalQueue) CloseView(view string) {
	if q == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	q.purgeLocked(view)
	delete(q.views, view)
}

// Push admits one frame. FrameOverflow is returned once for a view; later
// frames are rejected until Open, preventing repeated abort work.
func (q *TerminalQueue) Push(view string, data []byte) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed || !q.views[view] {
		return FrameRejected
	}
	if len(q.frames) > 0 && (len(q.frames) >= q.maxFrames || q.bytes+len(data) > q.maxBytes) {
		dropped := q.purgeLocked(view) + 1
		q.views[view] = false
		if q.counters != nil {
			q.counters.terminalDrops.Add(uint64(dropped))
			q.counters.terminalAborts.Add(1)
		}
		return FrameOverflow
	}
	q.frames = append(q.frames, terminalFrame{view: view, data: data})
	q.bytes += len(data)
	q.signalLocked()
	return FrameAdmitted
}

// ControlFirst returns a ready control frame before considering terminal data.
// A nil result means neither lane was ready at this instant.
func ControlFirst(control <-chan []byte, terminal *TerminalQueue) []byte {
	select {
	case b := <-control:
		return b
	default:
	}
	b, _ := terminal.Pop()
	return b
}

// Pop removes the oldest terminal frame without waiting.
func (q *TerminalQueue) Pop() ([]byte, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.frames) == 0 {
		q.drainSignalLocked()
		return nil, false
	}
	f := q.frames[0]
	q.frames[0] = terminalFrame{}
	q.frames = q.frames[1:]
	q.bytes -= len(f.data)
	if len(q.frames) == 0 {
		q.frames = nil
	} else {
		q.signalLocked()
	}
	return f.data, true
}

// Ready signals that Pop may have data. The signal is coalesced and never
// blocks a producer.
func (q *TerminalQueue) Ready() <-chan struct{} { return q.ready }

// Depth reports queued frames and bytes for diagnostics and tests.
func (q *TerminalQueue) Depth() (int, int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.frames), q.bytes
}

// Close releases all buffered data and rejects every later operation.
func (q *TerminalQueue) Close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	q.frames, q.views, q.bytes = nil, nil, 0
	q.drainSignalLocked()
}

func (q *TerminalQueue) purgeLocked(view string) int {
	dropped := 0
	kept := q.frames[:0]
	for _, f := range q.frames {
		if f.view == view {
			dropped++
			q.bytes -= len(f.data)
			continue
		}
		kept = append(kept, f)
	}
	for i := len(kept); i < len(q.frames); i++ {
		q.frames[i] = terminalFrame{}
	}
	q.frames = kept
	if len(q.frames) == 0 {
		q.frames = nil
		q.drainSignalLocked()
	}
	return dropped
}

func (q *TerminalQueue) signalLocked() {
	select {
	case q.ready <- struct{}{}:
	default:
	}
}

func (q *TerminalQueue) drainSignalLocked() {
	select {
	case <-q.ready:
	default:
	}
}
