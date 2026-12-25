package decisionformat

import (
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

// ResolvedNote adds who resolved a decision, and when, to note, which says what was decided. The flags and at (in the
// owner's time zone) come from the durable round, never from card prose. A withdrawal is the requester's before
// anything else, and a round with no flag was the owner's.
func ResolvedNote(l i18n.Lang, note string, at time.Time, withdrawn, byDefault, bySupervisor, byAgent bool) string {
	who := "decision_resolved_by_owner"
	switch {
	case withdrawn:
		who = "decision_resolved_withdrawn"
	case byDefault:
		who = "decision_resolved_by_default"
	case bySupervisor:
		who = "decision_resolved_by_supervisor"
	case byAgent:
		who = "decision_resolved_by_agent"
	}
	return note + "\n" + i18n.T(l, "assistant-reports.decision_resolved_at", i18n.Args{
		"who": i18n.T(l, "assistant-reports."+who), "when": at.Format("2006-01-02 15:04"),
	})
}
