package decisionformat

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

// A withdrawal is never credited to the owner, whatever else the round records.
func TestResolvedNoteSaysWhoAndWhen(t *testing.T) {
	at := time.Date(2026, 12, 20, 16, 5, 0, 0, time.UTC)
	for _, tc := range []struct {
		who                                         string
		withdrawn, byDefault, bySupervisor, byAgent bool
	}{
		{who: "decision_resolved_by_owner"},
		{who: "decision_resolved_withdrawn", withdrawn: true, byDefault: true, bySupervisor: true, byAgent: true},
		{who: "decision_resolved_by_default", byDefault: true, bySupervisor: true, byAgent: true},
		{who: "decision_resolved_by_supervisor", bySupervisor: true, byAgent: true},
		{who: "decision_resolved_by_agent", byAgent: true},
	} {
		want := "Chosen: Hold\n" + i18n.T(i18n.En, "assistant-reports.decision_resolved_at", i18n.Args{
			"who": i18n.T(i18n.En, "assistant-reports."+tc.who), "when": "2026-12-20 16:05"})
		if got := ResolvedNote(i18n.En, "Chosen: Hold", at, tc.withdrawn, tc.byDefault, tc.bySupervisor, tc.byAgent); got != want {
			t.Errorf("%s: note = %q, want %q", tc.who, got, want)
		}
	}
}
