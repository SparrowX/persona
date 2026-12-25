package sources

import (
	"slices"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestDailyReadStateRoundTripAndEndCommit(t *testing.T) {
	const day = "2026-12-24"
	st := &store.State{}
	first := &Source{}
	first.Begin(st, day)
	first.pending[entry.SrcAbout] = "7|2026-12-24"
	first.status[entry.SrcAbout+"/about"] = &entry.SourceStatus{
		Code: entry.SrcAbout, Name: "About Me", Units: 2, Lines: 3,
	}
	const sessionID = "agent-synthetic-session"
	first.listed[sessionID] = store.SeenSession{Last: day, ItemsRead: 2}
	first.hist = &store.HistoryRead{Offered: false, Gaps: []store.HistoryGap{{}}}

	raw, err := first.ExportDailyReadState()
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if len(raw) == 0 {
		t.Fatal("export returned empty state")
	}

	resumed := &Source{}
	resumed.Begin(st, day)
	if err := resumed.ImportDailyReadState(raw); err != nil {
		t.Fatalf("import: %v", err)
	}
	resumed.End(st, day, 1)

	if got := st.Cursors[entry.SrcAbout]; got != "7|2026-12-24" {
		t.Fatalf("committed about cursor = %q, want exported value", got)
	}
	if !slices.Contains(st.ActiveDays, day) {
		t.Fatalf("active days = %v, want %s", st.ActiveDays, day)
	}
	if got := st.SeenSessions[sessionID]; got == nil || got.ItemsRead != 2 {
		t.Fatalf("seen session = %+v, want restored item count", got)
	}
	if got := st.Sources[entry.SrcAbout+"/about"]; got == nil || got.Units != 2 {
		t.Fatalf("source status = %+v, want restored units", got)
	}
	if got := st.SessionHistory[day]; got == nil || len(got.Gaps) != 1 {
		t.Fatalf("session history = %+v, want one restored gap", got)
	}
}
