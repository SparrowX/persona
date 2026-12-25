package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/transcript"
)

// w122RetryDeps supplies the unavailable-model memory write during a retry.
type w122RetryDeps interface {
	W122NoteUnavailable(launcher, model string)
}

// W122RecordFailureResult stores the latest failure words and any reset time
// the words named on the chain.
func W122RecordFailureResult(r w122RecoveryTurn, result string) {
	r.W122RecoverySetLastResult(result)
	if t, ok := transcript.GatewayAvailableAgain(result, time.Now()); ok {
		t := t
		r.W122RecoverySetLastReset(&t)
	}
}

// W122PrepareRetry applies the same-model budget, used-model order and failure
// bookkeeping for the next recovery attempt while the caller holds n.mu. It
// returns toolSearchRetry when the one endpoint-refusal resend applies, and
// stop when the turn must not restart (the tool-search budget is spent, an
// ordinary failure already shown, or a strict turn would switch models).
// same reports whether the caller restarts on the same model.
func W122PrepareRetry(d w122RetryDeps, r w122RecoveryTurn, launcher, result string, unavailable, ordinary, toolSearch, strict bool, key, current, replyModel string) (toolSearchRetry, stop, same bool) {
	if toolSearch && assistantrecovery.ToolSearchRetry(r.W122RecoveryToolSearchRetriedPtr()) {
		r.W122RecoverySetRunning(true)
		return true, false, false
	}
	if !ordinary { // tool-search retry already spent: the user's to see
		return false, true, false
	}
	if unavailable {
		d.W122NoteUnavailable(launcher, key)
		if replyModel != "" && replyModel != key {
			d.W122NoteUnavailable(launcher, replyModel)
		}
	}
	if unavailable {
		assistantrecovery.SpendRetry(r.W122RecoveryRetried(), key)
	}
	same = assistantrecovery.SameModelRetry(r.W122RecoveryRetried(), key)
	if !same && strict {
		// Leave the chain for the result handler to clear from both the Node and the process.
		return false, true, false
	}
	if current != "" {
		r.W122RecoveryUsed()[current] = true
		r.W122RecoveryAppendTried(current)
	}
	if replyModel != "" && replyModel != current {
		r.W122RecoveryUsed()[replyModel] = true // an alias and the concrete model it resolved to share one retry budget
		r.W122RecoveryAppendTried(replyModel)
	}
	W122RecordFailureResult(r, result)
	r.W122RecoverySetRunning(true)
	return false, false, same
}

// W122FinishDecision reports the exhausted-marker and forced route-failure
// side effects a finished chain needs from its final result.
func W122FinishDecision(r w122RecoveryTurn) (exhausted bool, result string, resets *time.Time, tried []string, routeFailure bool) {
	result = r.W122RecoveryLastResult()
	resets = r.W122RecoveryLastReset()
	tried = r.W122RecoveryTriedOrder()
	exhausted = !r.W122RecoveryToolSearchRetried() || r.W122RecoverySwitched() || len(r.W122RecoveryRetried()) > 0
	routeFailure = r.W122RecoverySwitched() && assistantrecovery.ModelRouteUnavailable(result)
	return
}
