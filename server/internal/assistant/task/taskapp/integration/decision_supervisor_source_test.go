package integration_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
)

// supervisorSendText renders the transcript line the manager's own send paths persist:
// a plain agent_send / interrupt instruction carries a conversation source block; a side
// conversation additionally carries the side-conversation envelope (tools.go).
func supervisorSendText(kind string) string {
	text := "Please also check the failing tests."
	switch kind {
	case "side":
		return prompts.MessageSourceText(
			prompts.RenderSideConversation(text),
			prompts.SentSource("conv1", text),
		)
	default:
		return prompts.MessageSourceText(text, prompts.SentSource("conv1", text))
	}
}

func TestSupervisorSendHookDoesNotPauseDecision(t *testing.T) {
	for _, kind := range []string{"agent_send", "side", "interrupt"} {
		t.Run(kind, func(t *testing.T) {
			checkDecisionHook(t, supervisorSendText(kind))
		})
	}
}

func TestSupervisorSendTurnEndDoesNotWithdrawDecision(t *testing.T) {
	for _, kind := range []string{"agent_send", "side", "interrupt"} {
		t.Run(kind, func(t *testing.T) {
			checkDecisionTurn(t, supervisorSendText(kind))
		})
	}
}
