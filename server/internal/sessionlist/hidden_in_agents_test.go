package sessionlist

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgentsOnlyExcludesHiddenInAgentsWhileExactLookupKeepsIt(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	standalone := proto.Session{
		MachineID: "box", SessionID: "agent-manual", Assistant: false,
		Title: "Manual coding session", State: proto.StateWorking, UpdatedAt: now,
	}
	dispatched := proto.Session{
		MachineID: "box", SessionID: "agent-dispatched", Assistant: false, StartedByPersona: true,
		Title: "Dispatched fix", State: proto.StateNeedsYou, UpdatedAt: now.Add(time.Minute),
	}
	dispatched.SetHiddenInAgents(true)
	movedLark := proto.Session{
		MachineID: "box", SessionID: "conv-lark", Assistant: true, Origin: "lark_agent",
		Title: "Moved Lark chat", State: proto.StateIdle, UpdatedAt: now.Add(2 * time.Minute),
	}
	movedLark.SetListedInAgents(true)

	build := func(s proto.Session) Item {
		raw, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		return IndexedRow(s.MachineID, ListID(s.MachineID, s.SessionID), &s, false, "assistant", "", "", proto.SessionChildren{}, raw, Item{})
	}

	var idx Index
	idx.Replace("box", []Item{build(standalone), build(dispatched), build(movedLark)})

	// AgentsOnly query and counts exclude hidden_in_agents rows.
	agentsOpts := Options{AgentsOnly: true, Roots: true}
	page, err := idx.Query(agentsOpts)
	if err != nil {
		t.Fatal(err)
	}
	counts, err := idx.Counts(agentsOpts)
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 2 {
		t.Fatalf("AgentsOnly Total = %d, want 2", page.Total)
	}
	if counts.Total != 2 || counts.State[proto.StateNeedsYou] != 0 || counts.ActiveAgentsByMachine["box"] != 2 {
		t.Fatalf("AgentsOnly counts = %+v, want total=2 needs_you=0 active[box]=2", counts)
	}
	gotIDs := map[string]bool{}
	for _, row := range page.Sessions {
		var s proto.Session
		if err := json.Unmarshal(row.(json.RawMessage), &s); err != nil {
			t.Fatal(err)
		}
		gotIDs[s.SessionID] = true
	}
	if !gotIDs["agent-manual"] || !gotIDs["conv-lark"] || gotIDs["agent-dispatched"] {
		t.Fatalf("AgentsOnly rows = %+v, want agent-manual and conv-lark only", gotIDs)
	}

	// Exact session lookup (without AgentsOnly) still finds the dispatched Agent directly.
	exact, err := idx.Query(Options{Machine: "box", ID: ListID("box", "agent-dispatched")})
	if err != nil {
		t.Fatal(err)
	}
	if exact.Total != 1 || len(exact.Sessions) != 1 {
		t.Fatalf("exact lookup Total=%d len=%d, want 1", exact.Total, len(exact.Sessions))
	}

	// Search with AgentsOnly also excludes hidden_in_agents rows.
	searchOpts := Options{
		AgentsOnly: true,
		Roots:      true,
		Search:     "Dispatched",
		SearchContext: &SearchContext{
			Document: func(it Item) (SearchDocument, error) {
				var s proto.Session
				if err := json.Unmarshal(it.Full.(json.RawMessage), &s); err != nil {
					return SearchDocument{}, err
				}
				return SearchDocument{Title: s.Title, State: s.State, Assistant: s.Assistant}, nil
			},
		},
	}
	searchPage, err := idx.Query(searchOpts)
	if err != nil {
		t.Fatal(err)
	}
	if searchPage.Total != 0 {
		t.Fatalf("AgentsOnly search returned hidden_in_agents row: total=%d", searchPage.Total)
	}

	// Turning the setting off (clearing hidden_in_agents) restores the row to AgentsOnly immediately.
	dispatched.SetHiddenInAgents(false)
	idx.Replace("box", []Item{build(standalone), build(dispatched), build(movedLark)})
	page, err = idx.Query(agentsOpts)
	if err != nil {
		t.Fatal(err)
	}
	counts, err = idx.Counts(agentsOpts)
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 3 || counts.State[proto.StateNeedsYou] != 1 || counts.ActiveAgentsByMachine["box"] != 3 {
		t.Fatalf("after clearing hidden_in_agents: total=%d counts=%+v", page.Total, counts)
	}
}
