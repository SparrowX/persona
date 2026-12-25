package fleetinventory

import (
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// DecorateTodoLinks applies the fleet report's agent-session todo ownership and quiet mark to one machine's rows.
// When hideDispatched is true, conversation-dispatched task Agents are also marked HiddenInAgents so they stay
// attached under their owning conversation and task while being omitted from the Agents list (#40686).
// It lives here rather than in the convwork adapter because its map keys are fleet session pairs, not domain output.
func DecorateTodoLinks(machine string, sessions []proto.Session, links, completed map[[2]string]assistantwire.TodoLink,
	quiet map[[2]string]bool, hideDispatched bool) {
	for i := range sessions {
		key := [2]string{machine, sessions[i].SessionID}
		sessions[i].Todo = nil
		sessions[i].SetCompletedTodo(nil)
		var link assistantwire.TodoLink
		var linked bool
		if l, ok := links[key]; ok {
			sessions[i].Todo = &proto.TodoRef{ID: l.TodoID, Title: l.Title}
			link, linked = l, true
		} else if l, ok := completed[key]; ok {
			sessions[i].SetCompletedTodo(&proto.TodoRef{ID: l.TodoID, Title: l.Title, Cancelled: l.Cancelled})
			link, linked = l, true
		}
		sessions[i].Quiet = quiet[key]
		sessions[i].SetHiddenInAgents(hideDispatched && isConversationDispatchedAgent(&sessions[i], link, linked))
	}
}

// isConversationDispatchedAgent reports whether s is a non-assistant Agent session dispatched by a Persona
// conversation/task (as opposed to a standalone manually opened Agent merely linked to a todo later).
func isConversationDispatchedAgent(s *proto.Session, link assistantwire.TodoLink, linked bool) bool {
	if s.Assistant || s.SessionID == "" || !linked || !link.Task {
		return false
	}
	if link.Dispatched {
		return true
	}
	if !s.StartedByPersona {
		return false
	}
	return s.IsAgentIntroduced() || s.CreationID() == link.TodoID && link.TodoID != ""
}

// ApplySupervisedQuietUnread keeps opt-in supervisor-digested task sessions out of Unread while preserving Needs you escalations, awaiting-reply questions, and sessions the owner personally replied to.
func ApplySupervisedQuietUnread(mid string, list []proto.Session, digested func(string, string) bool) {
	for i := range list {
		row := &list[i]
		if row.Assistant || row.SessionID == "" {
			continue
		}
		if row.State == proto.StateNeedsYou || row.PendingInteractions > 0 || row.Status == proto.StatusBlocked || row.AwaitsReply {
			continue
		}
		if !digested(mid, row.SessionID) {
			continue
		}
		if row.State == proto.StateUnread {
			row.State = proto.StateIdle
		}
		if row.Todo != nil {
			t := *row.Todo
			t.Supervised = true
			row.Todo = &t
		} else if ct := row.CompletedTodo(); ct != nil {
			t := *ct
			t.Supervised = true
			row.SetCompletedTodo(&t)
		}
	}
}
