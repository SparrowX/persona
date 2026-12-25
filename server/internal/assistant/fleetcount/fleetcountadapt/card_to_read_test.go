package fleetcountadapt

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentviewwire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/proto"
)

// A card to read (terminal_only + answer_in) counts once in Needs you on both the Live Activity and the Agents list,
// even when the chat was opened/seen, offers no Allow/Deny action on the Live Activity (a tap opens the request), and
// lets go once the request is gone (answered in Orca).
func TestCardToReadLiveActivityAndWaitingState(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	sess := proto.Session{
		MachineID: "mac", SessionID: "s1", Title: "Demo", Status: proto.StatusBlocked, State: proto.StateNeedsYou,
		PendingInteractions: 1, UpdatedAt: now.Add(-time.Minute), SeenAt: now,
	}
	readOnly := proto.Interaction{
		ID: "orca_ro", MachineID: "mac", SessionID: "s1", Kind: proto.IxPermission, ToolName: "Bash",
		Summary: "rm -rf build", CreatedAt: now.Add(-time.Minute), TerminalOnly: true, AnswerIn: proto.AnswerAppOrca,
	}
	answerable := readOnly
	answerable.ID, answerable.TerminalOnly, answerable.AnswerIn = "orca_ok", false, ""

	// Read-only card: counted in Live Activity, no Interaction / InteractionCreatedAt buttons.
	var f Fleet
	if _, failed := outcome.Unpack(f.Agent("Mac", &sess, false)); failed != nil {
		t.Fatal(Log(failed))
	}
	if _, failed := outcome.Unpack(f.Card(&readOnly, false)); failed != nil {
		t.Fatal(Log(failed))
	}
	var st assistantwire.FleetState
	var waiting []*proto.Session
	f.LiveActivity("en", &st, &waiting, func(s *proto.Session) string { return s.Title })
	if st.NeedsYou != 1 || len(st.Items) != 1 || st.Items[0].Interaction != "" || st.Items[0].InteractionCreatedAt != "" {
		t.Fatalf("read-only LiveActivity = %+v, want NeedsYou=1 with empty Interaction", st)
	}

	// Agents list view: NeedsYou and Counted even though SeenAt > UpdatedAt.
	list := []proto.Session{sess}
	AttachViews(list, func(*proto.Session) bool { return false }, []proto.Interaction{readOnly})
	if v := list[0].View(); v == nil || v.Phase != agentviewwire.AgentPhaseNeedsYou || !v.Counted {
		t.Fatalf("read-only view = %+v, want needs_you counted", v)
	}

	// Contrast: an ordinary answerable permission card keeps its Interaction id for Live Activity buttons.
	var f2 Fleet
	if _, failed := outcome.Unpack(f2.Agent("Mac", &sess, false)); failed != nil {
		t.Fatal(Log(failed))
	}
	if _, failed := outcome.Unpack(f2.Card(&answerable, false)); failed != nil {
		t.Fatal(Log(failed))
	}
	var st2 assistantwire.FleetState
	var waiting2 []*proto.Session
	f2.LiveActivity("en", &st2, &waiting2, func(s *proto.Session) string { return s.Title })
	if st2.NeedsYou != 1 || len(st2.Items) != 1 || st2.Items[0].Interaction != answerable.ID || st2.Items[0].InteractionCreatedAt == "" {
		t.Fatalf("answerable LiveActivity = %+v, want Interaction=%s", st2, answerable.ID)
	}

	// Answered in Orca: card withdrawn, chat moves to working -> both Live Activity and Agents view let go.
	after := sess
	after.Status, after.State, after.PendingInteractions = proto.StatusWorking, proto.StateWorking, 0
	var f3 Fleet
	if _, failed := outcome.Unpack(f3.Agent("Mac", &after, false)); failed != nil {
		t.Fatal(Log(failed))
	}
	var st3 assistantwire.FleetState
	var waiting3 []*proto.Session
	f3.LiveActivity("en", &st3, &waiting3, func(s *proto.Session) string { return s.Title })
	if st3.NeedsYou != 0 || len(st3.Items) != 0 {
		t.Fatalf("after Orca answer LiveActivity = %+v, want NeedsYou=0", st3)
	}
	afterList := []proto.Session{after}
	AttachViews(afterList, func(*proto.Session) bool { return false }, nil)
	if v := afterList[0].View(); v == nil || v.Phase != agentviewwire.AgentPhaseWorking || v.Counted {
		t.Fatalf("after Orca answer view = %+v, want working uncounted", v)
	}
}
