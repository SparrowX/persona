package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Wave 12-2 fileless compaction-done snapshot rows. The node root owns the
// snapshot map and n.mu; this core filters expired entries and projects the
// remaining ones onto session rows.

// w122CompactDoneSnapshotTTL is how long a fileless settled compaction keeps
// being published as a session row.
const w122CompactDoneSnapshotTTL = 30 * time.Minute

// W122CompactSnapshotDeps is the snapshot map surface the row projection
// reads and prunes under the node lock.
type W122CompactSnapshotDeps interface {
	Lock()
	Unlock()
	SnapshotIDs() []string
	Snapshot(id string) (at time.Time, cwd string)
	DeleteSnapshot(id string)
}

// W122CompactDoneSnapshotRows returns the retained, unexpired snapshot rows
// (not yet decorated). Expired entries are dropped. The caller skips ids
// already covered by a real list row.
func W122CompactDoneSnapshotRows(d W122CompactSnapshotDeps, now time.Time) []proto.Session {
	d.Lock()
	defer d.Unlock()
	var out []proto.Session
	for _, id := range d.SnapshotIDs() {
		at, cwd := d.Snapshot(id)
		if now.Sub(at) > w122CompactDoneSnapshotTTL {
			d.DeleteSnapshot(id)
			continue
		}
		out = append(out, proto.Session{
			SessionID: id,
			Agent:     "claude",
			Status:    proto.StatusIdle,
			Cwd:       cwd,
			UpdatedAt: at,
		})
	}
	return out
}
