package orcahost

import (
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/orcart"
)

// SetClockForTest replaces the bridge's clock before Run starts.
func SetClockForTest(b *Bridge, now func() time.Time) { b.now = now }

// QueueSettleWindowForTest returns the stale-row settle window for queue edits without expected_queue.
func QueueSettleWindowForTest() time.Duration { return orcaQueueSettle }

// ApplyRowCapsForTest runs the production open-row capability builders (orcaControls then queueRow).
func ApplyRowCapsForTest(row *orcawire.SessionRow, agent string, opts *orcart.Options, st *orcart.Status) {
	b := NewBridge(nil, nil, nil, nil)
	orcaControls(row, agent, opts, st, true)
	b.queueRow(row, "chat", st)
}
