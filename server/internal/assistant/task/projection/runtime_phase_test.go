package projection

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestNormalizedRuntimePhase(t *testing.T) {
	working := assistantwire.TaskPhaseWorking
	preparing := assistantwire.TaskPhasePreparing
	reviewing := assistantwire.TaskPhaseReviewing
	waiting := assistantwire.TaskPhaseWaiting
	done := assistantwire.TaskPhaseDone

	for _, tc := range []struct {
		name   string
		core   assistantwire.CoreTaskPhase
		stored assistantwire.TaskPhase
		want   assistantwire.TaskPhase
	}{
		{name: "idle after done report hides stale working", core: assistantwire.CoreTaskPhaseIdle, stored: working, want: ""},
		{name: "needs you hides stale preparing", core: assistantwire.CoreTaskPhaseNeedsYou, stored: preparing, want: ""},
		{name: "pending review hides stale working", core: assistantwire.CoreTaskPhasePendingReview, stored: working, want: ""},
		{name: "waiting hides stale working", core: assistantwire.CoreTaskPhaseWaiting, stored: working, want: ""},
		{name: "done hides stale preparing", core: assistantwire.CoreTaskPhaseDone, stored: preparing, want: ""},
		{name: "cancelled hides stale working", core: assistantwire.CoreTaskPhaseCancelled, stored: working, want: ""},
		{name: "core working keeps the stage", core: assistantwire.CoreTaskPhaseWorking, stored: working, want: working},
		{name: "review stage stays while reviewing", core: assistantwire.CoreTaskPhasePendingReview, stored: reviewing, want: reviewing},
		{name: "waiting stage stays", core: assistantwire.CoreTaskPhaseWaiting, stored: waiting, want: waiting},
		{name: "done stage stays", core: assistantwire.CoreTaskPhaseDone, stored: done, want: done},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := NormalizedRuntimePhase(&assistantwire.TaskSummary{Phase: tc.core}, tc.stored)
			if got != tc.want {
				t.Fatalf("NormalizedRuntimePhase(core=%q, stored=%q) = %q, want %q", tc.core, tc.stored, got, tc.want)
			}
		})
	}

	if got := NormalizedRuntimePhase(nil, working); got != working {
		t.Fatalf("nil summary = %q, want stored %q", got, working)
	}
}
