package socketflow

import (
	"sync/atomic"

	"github.com/nwverse/persona/server/internal/proto"
)

// Counters are process-local, privacy-free backpressure totals. Every update is
// a single atomic add; snapshots never take the queue lock.
type Counters struct {
	dropSlow       atomic.Uint64
	fullAbort      atomic.Uint64
	terminalDrops  atomic.Uint64
	terminalAborts atomic.Uint64
}

// Snapshot is the internal health representation of Counters.
type Snapshot = proto.BackpressureSnapshot

// NoteDropSlow records one connection that exhausted its control queue.
func (c *Counters) NoteDropSlow() { c.dropSlow.Add(1) }

// NoteFullAbort records one Full view that was ended independently.
func (c *Counters) NoteFullAbort() { c.fullAbort.Add(1) }

// Snapshot reads a consistent set of independently monotonic totals.
func (c *Counters) Snapshot() Snapshot {
	return Snapshot{
		DropSlowTotal: c.dropSlow.Load(), FullAbortTotal: c.fullAbort.Load(),
		TerminalFramesDroppedTotal: c.terminalDrops.Load(), TerminalViewAbortsTotal: c.terminalAborts.Load(),
	}
}
