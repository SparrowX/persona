package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/proto"
)

// w122RecoveryTurn is the root recovery chain fields the model-selection and
// send worker reads and updates. The root assistantTurnRecovery implements
// it; the registry and the type itself stay in the node package.
type w122RecoveryTurn interface {
	W122RecoveryUsed() map[string]bool
	W122RecoveryFromModel() string
	W122RecoveryFromExecution() modelswitch.Execution
	W122RecoveryTriedOrder() []string
	W122RecoveryAppendTried(model string)
	W122RecoveryProbeFrom() string
	W122RecoverySetProbeFrom(model string)
	W122RecoverySetSwitched()
	W122RecoveryLastResult() string
	W122RecoveryLastReset() *time.Time
	W122RecoveryRetried() map[string]bool
	W122RecoveryToolSearchRetriedPtr() *bool
	W122RecoveryToolSearchRetried() bool
	W122RecoverySwitched() bool
	W122RecoverySetRunning(bool)
	W122RecoverySetLastResult(string)
	W122RecoverySetLastReset(*time.Time)
}

// w122RecoveryRunDeps is the Node state the recovery send worker uses.
type w122RecoveryRunDeps interface {
	w122SwitchDeps

	W122Logf(format string, args ...any)
	W122Models(ctx context.Context, launcher string) (proto.LauncherModels, error)
	W122ClaudeArg(launcher, id string) string
	W122Lock()
	W122Unlock()
	W122MarkUnavailableUsed(launcher string, used map[string]bool)
	W122FallbackFit(ctx context.Context, id, launcher string, list proto.LauncherModels, configured, current string) (need, prefer int, windows map[string]int)
}

// W122RunRecovery selects the next model for a non-same retry, records the
// switch, and invokes send. It returns sent=false when the chain finished
// without sending (the caller then has no post-send pending block). The
// execution pointer aliases the root modelExecution's embedded value so node-
// only fields are preserved by the root closure that performs the send.
func W122RunRecovery(d w122RecoveryRunDeps, turn w122RecoveryTurn, ctx context.Context, id, launcher string, e *modelswitch.Execution, current string, same, executionProtected bool, send func() error, finish func()) (sent bool, err error) {
	if !same && (executionProtected || d.W122Protected(id)) {
		// A recovery queued before an upgrade/handover must obey the current policy too.
		finish()
		return false, nil
	}
	if !same {
		list, listErr := d.W122Models(ctx, launcher)
		if listErr != nil {
			d.W122Logf("assistant %s: list fallback models: %v", id[:8], listErr)
			finish()
			return false, nil
		}
		list = assistantrecovery.ResolveListModels(list, func(modelID string) string { return d.W122ClaudeArg(launcher, modelID) })
		if resolved := assistantrecovery.ResolvedDefault(list, current); resolved != "" {
			turn.W122RecoveryUsed()[resolved] = true // the default that failed before naming its model: never selected again (#3495)
		}
		d.W122Lock()
		d.W122MarkUnavailableUsed(launcher, turn.W122RecoveryUsed()) // a model another chain found the gateway does not serve (#5234)
		d.W122Unlock()
		fitNeed, fitPrefer, fitWindows := d.W122FallbackFit(ctx, id, launcher, list, turn.W122RecoveryFromModel(), current)
		next, ok := assistantrecovery.NextModel(list, current, turn.W122RecoveryUsed(), assistantrecovery.NewFit(fitNeed, fitPrefer, fitWindows))
		if !ok {
			if fitNeed > 0 && len(fitWindows) > 0 {
				d.W122Logf("assistant %s: no fallback model left whose window holds %d tokens", id[:8], fitNeed)
			}
			finish()
			return false, nil
		}
		if w := fitWindows[next]; w > 0 {
			d.W122Logf("assistant %s: fallback %s (window %d) for a conversation needing %d", id[:8], next, w, fitNeed)
		}
		*e = W122ExecutionForModel(*e, list, next)
		e.PersistedModel = false
		e.FromRecovery = true
		assistantrecovery.MarkUsed(turn.W122RecoveryUsed(), list, next)
		turn.W122RecoveryAppendTried(next)
		d.W122Lock()
		turn.W122RecoverySetSwitched()
		if turn.W122RecoveryProbeFrom() == "" { // same lock as the result handler's probeFrom/lastResult reads/writes (#33387)
			turn.W122RecoverySetProbeFrom(assistantrecovery.ResolvedDefault(list, turn.W122RecoveryFromModel()))
		}
		probeFrom, lastResult, lastReset := turn.W122RecoveryProbeFrom(), turn.W122RecoveryLastResult(), turn.W122RecoveryLastReset()
		tried := turn.W122RecoveryTriedOrder()
		d.W122Unlock()
		// Publish the switch with the marker names so the apps show the model answering and why it moved (#7824).
		W122RecordSwitch(d, id, launcher, turn.W122RecoveryFromModel(), probeFrom, next,
			assistantrecovery.Reason(lastResult), lastReset, tried, turn.W122RecoveryFromExecution(), true)
	}
	return true, send()
}
