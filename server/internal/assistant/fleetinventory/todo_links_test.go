package fleetinventory

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestDecorateTodoLinksHideDispatchedAgents(t *testing.T) {
	dispatchedSource := proto.Session{MachineID: "box", SessionID: "s-dispatched-src"}
	dispatchedStart := proto.Session{MachineID: "box", SessionID: "s-assistant-start", StartedByPersona: true}
	dispatchedStart.SetAgentIntroduced(true)
	dispatchedCreation := proto.Session{MachineID: "box", SessionID: "s-creation", StartedByPersona: true}
	dispatchedCreation.SetCreationID("todo-creation")
	manualTerminalLinked := proto.Session{MachineID: "box", SessionID: "s-manual-linked", StartedByPersona: false}
	manualTodoSession := proto.Session{MachineID: "box", SessionID: "s-manual-todo", StartedByPersona: true}
	manualTodoSession.SetAgentIntroduced(true)
	movedConversation := proto.Session{MachineID: "box", SessionID: "conv-moved", Assistant: true, StartedByPersona: true}
	movedConversation.SetListedInAgents(true)
	completedDispatched := proto.Session{MachineID: "box", SessionID: "s-done-dispatched", StartedByPersona: true}
	completedDispatched.SetAgentIntroduced(true)

	links := map[[2]string]assistantwire.TodoLink{
		{"box", "s-dispatched-src"}:  {MachineID: "box", SessionID: "s-dispatched-src", TodoID: "todo-1", Title: "T1", Task: true, Dispatched: true},
		{"box", "s-assistant-start"}: {MachineID: "box", SessionID: "s-assistant-start", TodoID: "todo-2", Title: "T2", Task: true},
		{"box", "s-creation"}:        {MachineID: "box", SessionID: "s-creation", TodoID: "todo-creation", Title: "T3", Task: true},
		{"box", "s-manual-linked"}:   {MachineID: "box", SessionID: "s-manual-linked", TodoID: "todo-4", Title: "T4", Task: true},
		{"box", "s-manual-todo"}:     {MachineID: "box", SessionID: "s-manual-todo", TodoID: "todo-5", Title: "T5", Task: false},
		{"box", "conv-moved"}:        {MachineID: "box", SessionID: "conv-moved", TodoID: "todo-6", Title: "T6", Task: true, Dispatched: true},
	}
	completed := map[[2]string]assistantwire.TodoLink{
		{"box", "s-done-dispatched"}: {MachineID: "box", SessionID: "s-done-dispatched", TodoID: "todo-7", Title: "T7", Task: true},
	}

	rows := []proto.Session{
		dispatchedSource, dispatchedStart, dispatchedCreation,
		manualTerminalLinked, manualTodoSession, movedConversation, completedDispatched,
	}

	// Default off: nothing is marked hidden_in_agents.
	DecorateTodoLinks("box", rows, links, completed, nil, false)
	for _, row := range rows {
		if row.IsHiddenInAgents() {
			t.Fatalf("with hideDispatched=false, %s should not be hidden_in_agents", row.SessionID)
		}
	}

	// Enabled: only conversation-dispatched task Agents are marked hidden_in_agents.
	DecorateTodoLinks("box", rows, links, completed, nil, true)
	want := map[string]bool{
		"s-dispatched-src":  true,
		"s-assistant-start": true,
		"s-creation":        true,
		"s-manual-linked":   false,
		"s-manual-todo":     false,
		"conv-moved":        false,
		"s-done-dispatched": true,
	}
	for _, row := range rows {
		if got := row.IsHiddenInAgents(); got != want[row.SessionID] {
			t.Errorf("%s IsHiddenInAgents() = %v, want %v", row.SessionID, got, want[row.SessionID])
		}
	}

	// Disabling clears the flag cleanly.
	DecorateTodoLinks("box", rows, links, completed, nil, false)
	for _, row := range rows {
		if row.IsHiddenInAgents() {
			t.Fatalf("after disabling hideDispatched, %s stayed hidden_in_agents", row.SessionID)
		}
	}
}
