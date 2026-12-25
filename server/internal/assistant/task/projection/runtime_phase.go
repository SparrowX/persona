package projection

import "github.com/nwverse/persona/server/internal/assistantwire"

// NormalizedRuntimePhase hides a stage phase that Core has already left behind.
//
// SettleTodoWork moves canonical execution back to idle without clearing the stage ledger, so a finished report can
// leave "working" in the detail row even though Core says idle. Waiting, review and done stages remain valid while
// Core is in the corresponding phase.
func NormalizedRuntimePhase(summary *assistantwire.TaskSummary, stored assistantwire.TaskPhase) assistantwire.TaskPhase {
	if summary == nil {
		return stored
	}
	switch stored {
	case assistantwire.TaskPhaseWorking, assistantwire.TaskPhasePreparing:
	default:
		return stored
	}
	switch summary.Phase {
	case assistantwire.CoreTaskPhaseIdle, assistantwire.CoreTaskPhaseWaiting, assistantwire.CoreTaskPhaseNeedsYou,
		assistantwire.CoreTaskPhasePendingReview, assistantwire.CoreTaskPhaseDone, assistantwire.CoreTaskPhaseCancelled:
		return ""
	}
	return stored
}
