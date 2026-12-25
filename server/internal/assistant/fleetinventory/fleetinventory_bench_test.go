package fleetinventory

// Hot-path benchmarks for fleet inventory projections: unread quiet
// classification and projection, background-unread evidence and projection,
// settle-due scanning, session folding, assistant protection, prefix
// validation and pending-card filing. Fixtures are immutable or converge to a
// fixed point per iteration.

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentviewwire"
	"github.com/nwverse/persona/server/internal/assistant/spacework"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func rapidFIBenchRow(id, origin string) proto.Session {
	s := proto.Session{
		MachineID: "mac", SessionID: id, Title: "Session " + id, Status: proto.StatusDone, State: proto.StateUnread,
		Origin: origin, LastText: "Completed all checks cleanly.",
		UpdatedAt: time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC),
	}
	s.SetView(&agentviewwire.AgentView{Phase: agentviewwire.AgentPhaseDone})
	return s
}

func rapidFIBenchCtx() UnreadQuietContext {
	return NewUnreadQuietContext(
		time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC),
		UnreadQuietPolicy{
			HideBackgroundUnread:  true,
			HideRoutineTaskUnread: true,
			QuietOrigins:          []string{"lark_agent", "extension", "channel"},
			QuietPrefixes:         []string{"/cmd \u00b7", "@bot \u00b7"},
			SettleHours:           72,
		},
		func(string) (time.Time, bool) { return time.Time{}, true },
		nil, nil, nil,
	)
}

func BenchmarkRapidClassifyUnreadQuiet(b *testing.B) {
	row := rapidFIBenchRow("bench-1", "lark_agent")
	row.Title = "/cmd \u00b7 daily check"
	row.UpdatedAt = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	ctx := rapidFIBenchCtx()
	b.ReportAllocs()
	for b.Loop() {
		if ok, why := ClassifyUnreadQuiet(&row, ctx); !ok || why == "" {
			b.Fatalf("classification = %v %q", ok, why)
		}
	}
}

func BenchmarkRapidProjectUnreadQuiet(b *testing.B) {
	list := make([]proto.Session, 32)
	for i := range list {
		row := rapidFIBenchRow(fmt.Sprintf("bench-%d", i), "lark_agent")
		row.Title = "/cmd \u00b7 daily check"
		list[i] = row
	}
	ctx := rapidFIBenchCtx()
	b.ReportAllocs()
	for b.Loop() {
		if folded := ProjectUnreadQuiet(list, ctx); len(folded) != len(list) {
			b.Fatalf("folded = %d, want %d", len(folded), len(list))
		}
	}
}

func BenchmarkRapidBackgroundUnread(b *testing.B) {
	row := rapidFIBenchRow("bench-bg", "")
	row.SourceKind = proto.SourceRuntime
	row.StartedByPersona = true
	row.Hierarchy = &proto.SessionHierarchy{ScheduledRun: true, View: &agentviewwire.AgentView{Phase: agentviewwire.AgentPhaseDone}}
	b.ReportAllocs()
	for b.Loop() {
		if !BackgroundUnread(&row) {
			b.Fatal("expected background unread")
		}
	}
}

func BenchmarkRapidProjectBackgroundUnread(b *testing.B) {
	base := make([]proto.Session, 32)
	for i := range base {
		row := rapidFIBenchRow(fmt.Sprintf("bench-bg-%d", i), "")
		row.SourceKind = proto.SourceRuntime
		row.StartedByPersona = true
		row.Hierarchy = &proto.SessionHierarchy{ScheduledRun: true, View: &agentviewwire.AgentView{Phase: agentviewwire.AgentPhaseDone}}
		base[i] = row
	}
	unattended := func(string) bool { return true }
	b.ReportAllocs()
	for b.Loop() {
		list := slices.Clone(base)
		ProjectBackgroundUnread(list, true, unattended)
		if !list[0].BackgroundUnread() {
			b.Fatal("expected projected background unread")
		}
	}
}

func BenchmarkRapidUnreadSettleDue(b *testing.B) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	list := make([]proto.Session, 32)
	for i := range list {
		row := rapidFIBenchRow(fmt.Sprintf("bench-due-%d", i), "")
		row.UpdatedAt = now.Add(-10 * time.Hour)
		list[i] = row
	}
	ctx := NewUnreadQuietContext(now, UnreadQuietPolicy{SettleHours: 72},
		func(string) (time.Time, bool) { return now.Add(-100 * time.Hour), true }, nil, nil, nil)
	b.ReportAllocs()
	for b.Loop() {
		if due := UnreadSettleDue(list, ctx); due.IsZero() {
			b.Fatal("expected a future due time")
		}
	}
}

func rapidFIBenchSessions(n int) []proto.Session {
	list := make([]proto.Session, 0, n)
	root := proto.Session{MachineID: "m0", SessionID: "r0", State: proto.StateWorking}
	list = append(list, root)
	for i := 1; i < n; i++ {
		s := proto.Session{MachineID: "m0", SessionID: fmt.Sprintf("s%d", i), State: proto.StateWorking, ParentSessionID: "r0"}
		if i%3 == 0 {
			s.State = proto.StateNeedsYou
		}
		if i%5 == 0 {
			s.SetParentAgentID("r0")
		}
		list = append(list, s)
	}
	return list
}

func BenchmarkRapidFoldSessions(b *testing.B) {
	list := rapidFIBenchSessions(64)
	b.ReportAllocs()
	for b.Loop() {
		if f := FoldSessions(list, nil); len(f.under) == 0 {
			b.Fatal("no rows folded")
		}
	}
}

func BenchmarkRapidFoldFleet(b *testing.B) {
	lists := map[string][]proto.Session{
		"m0": rapidFIBenchSessions(32),
		"m1": rapidFIBenchSessions(32),
	}
	b.ReportAllocs()
	for b.Loop() {
		if folds := FoldFleet(lists, nil); len(folds) != 2 {
			b.Fatalf("folds = %d", len(folds))
		}
	}
}

func BenchmarkRapidFoldApply(b *testing.B) {
	list := rapidFIBenchSessions(64)
	f := FoldSessions(list, nil)
	b.ReportAllocs()
	for b.Loop() {
		rows := slices.Clone(list)
		f.Apply(rows)
		if rows[1].Hierarchy == nil || rows[1].Hierarchy.FoldedUnder == "" {
			b.Fatal("expected a folded child row")
		}
	}
}

func BenchmarkRapidAssistantProtected(b *testing.B) {
	sup := "sup-1"
	profile := &assistantwire.Profile{Main: "main-1", BackgroundSupervisor: &sup}
	view := assistantwire.SessionView{Origin: "task"}
	b.ReportAllocs()
	for b.Loop() {
		if prot, known := AssistantProtected("task-1", "main-1", "", "Persona", nil, profile, true, true, true, false, false, view); prot || !known {
			b.Fatalf("AssistantProtected = %v %v", prot, known)
		}
	}
}

func BenchmarkRapidValidateUnreadQuietPrefixes(b *testing.B) {
	in := []string{" /cmd \u00b7 ", "@bot \u00b7", "/cmd \u00b7", "@bot \u00b7", "daily check"}
	b.ReportAllocs()
	for b.Loop() {
		if out, err := ValidateUnreadQuietPrefixes(in); err != nil || len(out) != 3 {
			b.Fatalf("out=%v err=%v", out, err)
		}
	}
}

func BenchmarkRapidFileCards(b *testing.B) {
	snap := make([]proto.Interaction, 64)
	for i := range snap {
		snap[i] = proto.Interaction{ID: fmt.Sprintf("ix-%d", i), MachineID: "MAC", SessionID: fmt.Sprintf("s%d", i%8)}
	}
	want := map[string]map[string]bool{"mac": {}}
	for i := range 8 {
		want["mac"][fmt.Sprintf("s%d", i)] = true
	}
	place := func(_, sid string) (string, string, string, string, []string) {
		if sid == "s1" {
			return "pc", "s0", "", "", []string{"s-mid"}
		}
		return "", "", "", "", nil
	}
	canonical := strings.ToLower
	b.ReportAllocs()
	for b.Loop() {
		if got := FileCards(snap, want, canonical, place); len(got) == 0 {
			b.Fatal("no cards filed")
		}
	}
}

func BenchmarkRapidCardTodosAndTellCards(b *testing.B) {
	cards := make([]proto.Interaction, 16)
	for i := range cards {
		cards[i] = proto.Interaction{
			ID: fmt.Sprintf("ix-%d", i), SessionID: fmt.Sprintf("s%d", i%4),
			TodoID: wireids.TodoID(fmt.Sprintf("own-%d", i)),
			Titles: proto.CardTitles{SessionTodo: wireids.TodoID(fmt.Sprintf("lent-%d", i))},
		}
	}
	var runs spacework.Runs
	runs.Add("s0", "now", "mac", "")
	of := func(map[string]bool) spacework.Runs { return runs }
	b.ReportAllocs()
	for b.Loop() {
		if ids := CardTodos(cards, of); len(ids) == 0 {
			b.Fatal("no todos")
		}
		if told := TellCards(cards); len(told.Titles) != len(cards) {
			b.Fatalf("titles = %d", len(told.Titles))
		}
	}
}
