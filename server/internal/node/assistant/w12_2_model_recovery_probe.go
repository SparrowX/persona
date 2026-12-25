package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/proto"
)

// w122ProbeDeps is the node state probeModelRecoveries reads and updates.
// W122Lock/W122Unlock guard n.mu; the snapshot/read helpers take the state
// lock under it in the established n.mu -> state.mu order.
type w122ProbeDeps interface {
	W122Lock()
	W122Unlock()
	W122ProbeSnapshot() map[string]W122ModelSession
	W122RecoveryMarksAll() map[string]*proto.ModelRecovery
	W122RecoveryMark(id string) *proto.ModelRecovery
	W122ProbeSession(id string, live *proto.ModelRecovery, fromLive bool) (launcher string, marker *proto.ModelRecovery)
	W122Probe(ctx context.Context, launcher, model string) bool
	W122PutLocked(id string, r *proto.ModelRecovery)
	W122Persist(id string)
	W122Notify()
}

// W122ProbeRecoveries probes every protected conversation on a fallback and
// flips its marker to Returning when the configured model answers. The actual
// switch happens on the next request.
func W122ProbeRecoveries(d w122ProbeDeps, ctx context.Context) {
	d.W122Lock()
	sessions := d.W122ProbeSnapshot()
	launchers := make(map[string]string, len(sessions))
	persisted := make(map[string]*proto.ModelRecovery, len(sessions))
	for id, st := range sessions {
		launchers[id] = st.Launcher()
		if st.Recovery() != nil {
			persisted[id] = st.Recovery()
		}
	}
	targets := assistantrecovery.CollectProbeTargets(d.W122RecoveryMarksAll(), persisted, launchers)
	d.W122Unlock()
	for id, want := range targets {
		if ctx.Err() != nil {
			return
		}
		cctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		ok := d.W122Probe(cctx, want.Launcher(), want.ProbeFrom())
		cancel()
		if !ok {
			continue
		}
		updated := false
		d.W122Lock()
		live := d.W122RecoveryMark(id)
		curLauncher, r := d.W122ProbeSession(id, live, want.FromLive())
		if assistantrecovery.ProbeTargetCurrent(r, want.From(), want.ProbeFrom(), want.To(), want.At(), want.Launcher(), curLauncher) {
			c := *r
			c.Returning = true
			d.W122PutLocked(id, &c)
			updated = true
		}
		d.W122Unlock()
		if updated {
			d.W122Persist(id)
			d.W122Notify()
		}
	}
}
