package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

// Wave 12-2 cache-warm sweep and tripped-proxy recycling. The reaper never
// waits on a model service; a missing role/policy or changed execution
// discards the cache entry.

// RecycleTrippedCacheWarm runs under assistantLife. The result reader starts it
// separately so an in-flight send can finish waiting for controls or
// compaction without waiting on the reader.
func RecycleTrippedCacheWarm(d CacheWarmDeps, p Proc) bool {
	id := p.W122ID()
	subagentActive := p.W122Agent() == "claude" && p.W122Alive() && d.HasRunningSubagent(id)
	d.Lock()
	if d.ProcessSession(id) != p {
		d.Unlock()
		return true
	}
	p.W122Lock()
	working := p.W122WorkingLocked() || subagentActive
	busy, turnErr, turnKind := p.W122Busy(), p.W122TurnError(), p.W122TurnErrorKind()
	p.W122Unlock()
	if p.W122Alive() && working {
		d.Unlock()
		return false
	}
	d.Unlock()
	if !busy && turnErr != "" {
		// Preserve a result without a transcript entry before an immediate send can register the replacement.
		d.RememberExitError(id, turnErr, turnKind, p)
	}
	return d.StopAndWaitOne(p) == 0
}

// SweepCacheWarm refreshes each cache entry at most once at a time.
func SweepCacheWarm(d CacheWarmDeps, ctx context.Context, now time.Time) {
	b := d.Store()
	b.Lock()
	b.PruneBreakers(b.Now())
	for id, e := range b.Entries() {
		if e.Checking() {
			continue
		}
		e.SetChecking(true)
		go func(id string, e WarmEntry) {
			defer b.FinishCheck(id, e)
			check, cancel := context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			launcher, current, known := d.AssistantModelDecision(check, id)
			if current.Visitor || d.IsVisitorSession(id) || current.IsRouter() || d.IsRouterSession(id) || d.ExecutionFingerprint(e.Launcher(), modelswitch.Execution{}) != e.Stamp() || !known || launcher != e.Launcher() || current.Model != e.Execution().Model || current.Effort != e.Execution().Effort || current.Fingerprint != e.Execution().Fingerprint || current.IsMain != e.Execution().IsMain || current.Interactive != e.Execution().Interactive || current.SupervisionInstructions != e.Execution().SupervisionInstructions || current.StyleResolved && current.StyleInstructions != e.Execution().StyleInstructions || current.SystemPromptResolved && current.SystemPrompt != e.Execution().SystemPrompt || d.OriginToolPolicy(current.Origin) != d.OriginToolPolicy(e.Execution().Origin) {
				e.Proxy().Forget()
				return
			}
			p := d.LocalSessionProc(id)
			idle := !d.RuntimeSessionID(id)
			if status, ok := d.RuntimeStatus(id); ok {
				idle = status == proto.StatusIdle || status == proto.StatusDone
				if d.RuntimeActiveCompaction(id) {
					idle = false
				}
			}
			if p != nil {
				subagentActive := p.W122Agent() == "claude" && p.W122Alive() && d.HasRunningSubagent(id)
				p.W122Lock()
				idle = !p.W122WorkingLocked() && !subagentActive
				p.W122Unlock()
			}
			e.Proxy().Tick(ctx, now, current.CacheKeepalive, idle)
		}(id, e)
	}
	b.Unlock()
}
