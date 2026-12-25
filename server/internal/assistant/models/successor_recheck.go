package models

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// SuccessorRecheckWait bounds how long a stopped task's next agent waits for the recheck of the launcher it was
// refused for, as it is right after a start there failed. The shortest client wait for the message that asked for the
// agent is Android's 15 s read timeout for POST /api/v1/assistant/conversations/{id}/route, and a recheck that passes
// late is followed in the same request by a second resolve and the start itself, so the wait keeps about half of that
// for them: a reply past the client's timeout would show the message as failed while the agent has it, and a resend
// (the route has no dedup key) would send it twice. Past the wait the message is refused as being rechecked and the
// recheck runs on, so the next message has its result.
const SuccessorRecheckWait = 7 * time.Second

// startRecheckable reports whether a probe can settle r. A terminal-shell failure clears only with a real start, and a
// sign-in or a usage limit keeps its own check interval, so a start refused for one of those stays refused.
func startRecheckable(r LauncherHealth) bool {
	return r.Unusable() && r.State != HealthNotLoggedIn && r.Kind != ErrKindNotInTerminal && r.Kind != ErrKindUsageLimit && !r.AgyQuota()
}

// freshStartFailureLocked reports, with the health book's lock held, whether r is a start's failure that no recheck has
// settled yet: its recheck is still running, or it came after the last one was claimed (inside HealthRecheckThrottle
// the start could not claim its own).
func (c *Component) freshStartFailureLocked(r LauncherHealth, key string) bool {
	return r.Source == HealthSourceStart && (c.health.Recheck[key] != nil || r.CheckedAt.After(c.health.RecheckAt[key]))
}

func (c *Component) freshStartFailure(r LauncherHealth, machine, launcher string) bool {
	c.health.Mu.Lock()
	defer c.health.Mu.Unlock()
	return c.freshStartFailureLocked(r, HealthKey(machine, launcher))
}

// recheckRefusedStart decides a start that was refused while launcher may be marked unusable on machine. A launcher
// usable again (its recheck finished after the refusal was decided) gives retry at once. A start's failure that no
// recheck has settled yet is rechecked: the start's own running recheck is joined, or one is started even inside
// HealthRecheckThrottle (the single flight keeps it to one per launcher), and waited for at most SuccessorRecheckWait:
// retry when it cleared the launcher, so the same launch can be resolved again, and pending when the wait ran out while
// it goes on. Any other failing record is refused as before, with no probe.
func (c *Component) recheckRefusedStart(ctx context.Context, machine, launcher string) (retry, pending bool) {
	r, bad := c.LauncherUnusable(ctx, machine, launcher)
	if !bad || !startRecheckable(r) || !c.freshStartFailure(r, machine, launcher) {
		return !bad, false
	}
	// The claim tests the record again under the book's lock, so a recheck that settled it in between is not repeated.
	key := HealthKey(machine, launcher)
	rc, run, observed := c.claimHealthRecheck(ctx, machine, launcher, 0, func(cur LauncherHealth) bool {
		return startRecheckable(cur) && c.freshStartFailureLocked(cur, key)
	})
	if rc == nil {
		_, bad = c.LauncherUnusable(ctx, machine, launcher)
		return !bad, false
	}
	if run { // the start's own recheck, which it could not claim: record its failure as the start's would
		go c.runHealthRecheck(context.WithoutCancel(ctx), machine, launcher, rc, true, observed)
	}
	wait := time.NewTimer(SuccessorRecheckWait)
	defer wait.Stop()
	select {
	case <-rc.done:
	case <-wait.C:
		return false, true
	case <-ctx.Done():
		return false, false
	}
	_, bad = c.LauncherUnusable(ctx, machine, launcher)
	return !bad, false
}

// successorAfterRefusal gives a successor start refused for an unavailable channel one recheck of its own launcher on
// the same machine: resolve runs the same launch again when the recheck cleared it, and a recheck still running past
// SuccessorRecheckWait answers that the start just failed and is being rechecked. Any other refusal is err itself.
func (c *Component) successorAfterRefusal(ctx context.Context, m assistantwire.Device, launcher string, err error,
	resolve func() (assistantwire.ResolvedLaunchWire, *TierPick, error)) (assistantwire.ResolvedLaunchWire, *TierPick, error) {
	refusal, ok := errors.AsType[*assistantwire.LaunchRefusalError](err)
	if !ok || refusal.Code != assistantwire.LaunchFailChannelUnavailable || launcher == "" {
		return assistantwire.ResolvedLaunchWire{}, nil, err
	}
	switch retry, pending := c.recheckRefusedStart(ctx, m.ID, launcher); {
	case retry:
		return resolve()
	case pending:
		channel := launcher
		if alias, found := c.ExecDecl(ctx).Alias(launcher); found && alias.Spec.Channel != "" {
			channel = alias.Spec.Channel
		}
		return assistantwire.ResolvedLaunchWire{}, nil, &assistantwire.LaunchRefusalError{
			Code: assistantwire.LaunchFailChannelUnavailable,
			Message: i18n.T(c.RequestCtxLang(ctx), "assistant-execution.reason_channel_rechecking",
				i18n.Args{"machine": cmp.Or(m.Name, m.ID), "channel": channel}),
		}
	}
	return assistantwire.ResolvedLaunchWire{}, nil, err
}
