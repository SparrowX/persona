package node

import (
	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/proto"
)

// classifyAgyTurnErrorKind forwards turn-error classification (retained for assistant_turn_failure_test.go).
func classifyAgyTurnErrorKind(text string) string {
	return agytranscript.ClassifyTurnErrorKind(text)
}

// applyAgyActivity puts the newest landed tool call on the row as its activity (#26900).
func (n *Node) applyAgyActivity(s *proto.Session, turn agyTurnEvidence) {
	agytranscript.ApplyActivity(s, turn, n.live.agyOff.Load())
}

// applyAgyTurnEvidence annotates the engine state for readers. The engine still supplies the control state.
func (n *Node) applyAgyTurnEvidence(s *proto.Session, conversation string, turn agyTurnEvidence) {
	if conversation == "" || n.agyConversation(s.SessionID, s.PaneID) != conversation {
		return
	}
	n.mu.Lock()
	r := n.agyReports[s.PaneID]
	n.mu.Unlock()
	agytranscript.ApplyTurnEvidence(s, conversation, turn, n.live.agyOff.Load(), agytranscript.TurnReport{
		Conversation:    r.conversation,
		Event:           r.event,
		PromptDigest:    r.promptDigest,
		InvocationSteps: r.invocationSteps,
		Settled:         r.settled,
		At:              r.at,
	})
}
