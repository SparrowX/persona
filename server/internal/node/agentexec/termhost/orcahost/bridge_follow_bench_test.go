package orcahost

import (
	"io"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
)

// One look at an open chat of a long journal: most find nothing, the others bring a call that ended. The fake answers from
// memory, so this is the bridge's own time and the socket's; Orca's is measured in docs/integrations/orca.md.
func BenchmarkLookAtAnOpenChat(b *testing.B) {
	for name, writes := range map[string]bool{"nothing new": false, "a call ended": true} {
		b.Run(name, func(b *testing.B) {
			j := benchJournal()
			br := benchBridge(b, j)
			br.local, br.peer, br.orcaOf = &watchLocal{}, rpc.New("o", io.Discard), map[string]string{openedID: pagedID}
			o := br.opened(b.Context(), openedID, orcaWatchParams{}, func() {})
			j.Write("tool:last", called("last", "shell", `{"command":"make"}`, "running"))
			br.look(b.Context(), o, time.Now())
			b.ReportAllocs()
			for b.Loop() {
				if writes {
					j.Write("tool:last", called("last", "shell", `{"command":"make"}`, "completed", ended("ok", 0)))
				}
				br.look(b.Context(), o, time.Now())
			}
		})
	}
}
