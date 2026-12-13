package node

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/modelretry"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	agyQuotaProbeLease = assistantCompactTimeout + 5*time.Minute
	agyQuotaSpacing    = 10 * time.Minute
)

// Keep account backoff separate from per-session latches. Sessions may be
// refreshed, pruned or replaced during a quota outage. Only a probe can close it.
type agyIdleQuotaGate struct {
	mu      sync.RWMutex
	state   devicewire.AgyIdleQuotas
	durable bool
	pending map[string]devicewire.AgyIdleQuota
	probing map[string]bool
}

func (g *agyIdleQuotaGate) restore(state *devicewire.AgyIdleQuotas) {
	if state == nil {
		return // Older manager. Still enforce backoff for the lifetime of this node.
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.state = *state
	g.durable = true
}

// Keep unacknowledged terminal results effective locally. Reservations only
// take effect after the manager confirms the write.
func (g *agyIdleQuotaGate) history(scope string) devicewire.AgyIdleQuota {
	if q, ok := g.pending[scope]; ok {
		return q
	}
	return g.state.Scopes[scope]
}

func agyIdleQuotaScope(h *runtimeConn, row proto.Session) string {
	launcher := cmp.Or(row.Launcher, h.helloLauncher(), agyAgent)
	return proto.AgyAccountScope(launcher, runtimeQuotaScope(h.id(), launcher))
}

func agyQuotaFailure(err error) bool {
	if err == nil {
		return false
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		switch strings.ToLower(re.Code) {
		case proto.TurnErrorUsageLimit, "resource_exhausted", "resourceexhausted", "quota_exhausted", "insufficient_quota", "429":
			return true
		}
	}
	message := err.Error()
	if message == "" || assistantwire.GatewayCapacityText(message) {
		return false
	}
	lower := strings.ToLower(strings.TrimSpace(message))
	return classifyAgyTurnErrorKind(message) == proto.TurnErrorUsageLimit || modelretry.RateLimited(message) ||
		strings.Contains(lower, "resource_exhausted") || strings.Contains(lower, "resourceexhausted") ||
		strings.HasPrefix(lower, "quota exceeded") || strings.HasPrefix(lower, "quota exhausted") ||
		strings.HasPrefix(lower, "usage_limit")
}

func agyQuotaCooldown(failures int) time.Duration {
	return 15 * time.Minute << min(3, max(0, failures-1))
}

// canStart is called both before spending a sweep slot and under the admission
// lock. The lease bounds a crashed probe. A live one owns its slot until done,
// even if the clock jumps forward or the runtime reports a checkpoint.
func (g *agyIdleQuotaGate) canStart(scope string, now time.Time) bool {
	q := g.history(scope)
	if q.Failures > 0 {
		return !g.probing[scope] && now.Sub(q.FailedAt) >= agyQuotaCooldown(q.Failures) &&
			now.Sub(q.LastStart) >= agyQuotaProbeLease
	}
	return now.Sub(q.LastStart) >= agyQuotaSpacing && now.Sub(q.PreviousStart) >= time.Hour
}

func (g *agyIdleQuotaGate) ready(scope string, row proto.Session, now time.Time) (ready, retry bool) {
	// An optional pre-input compact must never queue behind a manager write.
	if !g.mu.TryRLock() {
		return false, false
	}
	defer g.mu.RUnlock()
	q := g.history(scope)
	// A failed compact can advance updated_at. Reuse its established idle
	// eligibility through the same settlement grace as the success watermark.
	return g.canStart(scope, now), q.Failures > 0 && q.RetrySession == row.SessionID &&
		!row.UpdatedAt.After(q.FailedAt.Add(5*time.Second))
}

type agyQuotaPermit struct {
	scope string
	probe bool
	start time.Time
}

func (n *Node) reserveAgyQuota(scope string, now time.Time) (agyQuotaPermit, bool) {
	g := &n.agyQuota
	if !g.mu.TryRLock() {
		return agyQuotaPermit{}, false
	}
	q := g.history(scope)
	g.mu.RUnlock()
	permit := agyQuotaPermit{scope: scope, start: now}
	if q.Failures == 0 && now.Sub(q.LastStart) >= time.Hour {
		return permit, true // Healthy traffic needs no manager round trip.
	}
	if !g.mu.TryLock() {
		return agyQuotaPermit{}, false
	}
	defer g.mu.Unlock()
	if !g.canStart(scope, now) {
		return agyQuotaPermit{}, false
	}
	q = g.history(scope)
	permit.probe = q.Failures > 0
	q.PreviousStart, q.LastStart = q.LastStart, now.UTC()
	if !n.writeAgyQuota(scope, q) {
		return agyQuotaPermit{}, false
	}
	if permit.probe {
		if g.probing == nil {
			g.probing = make(map[string]bool)
		}
		g.probing[scope] = true
	}
	return permit, true
}

// finishAgyQuota sees only the terminal result, never a send acknowledgement
// or checkpoint. Late failures of parallel pre-outage starts count just once.
func (n *Node) finishAgyQuota(p agyQuotaPermit, id string, success, quota bool) {
	if !p.probe && !quota {
		return
	}
	now := n.agyNow()
	g := &n.agyQuota
	g.mu.Lock()
	defer g.mu.Unlock()
	q := g.history(p.scope)
	if p.probe {
		delete(g.probing, p.scope)
		if !q.LastStart.Equal(p.start) || q.Failures == 0 {
			return
		}
	} else if q.Failures > 0 || p.start.Before(q.LastStart) {
		return
	}
	if success {
		q = devicewire.AgyIdleQuota{LastStart: p.start.UTC()}
	} else {
		q = devicewire.AgyIdleQuota{Failures: min(q.Failures+1, 4), FailedAt: now.UTC(), RetrySession: id}
	}
	if g.pending == nil {
		g.pending = make(map[string]devicewire.AgyIdleQuota)
	}
	g.pending[p.scope] = q
	n.writeAgyQuota("", devicewire.AgyIdleQuota{})
}

// writeAgyQuota runs under the quota gate only, never the session-state lock.
// Save pending results together with an optional reservation.
func (n *Node) writeAgyQuota(scope string, reservation devicewire.AgyIdleQuota) bool {
	g := &n.agyQuota
	next := g.state
	next.Scopes = maps.Clone(next.Scopes)
	if next.Scopes == nil {
		next.Scopes = make(map[string]devicewire.AgyIdleQuota)
	}
	maps.Copy(next.Scopes, g.pending)
	if scope != "" {
		next.Scopes[scope] = reservation
	}
	if g.durable {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		var reply devicewire.SaveAgyIdleQuotasReply
		if err := n.peer.Call(ctx, devicewire.MethodSaveAgyIdleQuotas, next, &reply); err != nil {
			n.logger.Printf("agy: persisting idle compaction quota: %v", err)
			return false
		}
		if !reply.Saved {
			// The revision covers the whole machine. Keep results for accounts
			// the winning write did not touch, but never overwrite its lease.
			// UTC timestamps compare identically after the wire round trip.
			for key := range g.pending {
				if reply.State.Scopes[key] != g.state.Scopes[key] {
					delete(g.pending, key)
				}
			}
			g.state = reply.State
			return false
		}
		next.Revision = reply.State.Revision
	}
	g.state, g.pending = next, nil
	return true
}

func (n *Node) flushAgyQuota() {
	g := &n.agyQuota
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.pending) != 0 {
		n.writeAgyQuota("", devicewire.AgyIdleQuota{})
	}
}
