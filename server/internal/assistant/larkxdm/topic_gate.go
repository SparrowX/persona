package larkxdm

import (
	"bytes"
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/rpc"
)

type topicModel interface {
	Chat(context.Context, ai.Request) (ai.Reply, error)
}

// StartAdmitted keeps the legacy path for existing direct messages without topic rules.
func (s *Service) StartAdmitted(ctx context.Context, method string, turn assistantwire.LarkxDMGuestTurn, model func(string) *ai.Client) error {
	if method == assistantwire.MethodGuardedGuest || turn.Guarded || turn.Group {
		return s.StartGuarded(ctx, turn, model("inbox.triage"))
	}
	return s.Start(ctx, turn)
}

// StartGuarded runs before accessing even a previously bound guest session.
func (s *Service) StartGuarded(ctx context.Context, turn assistantwire.LarkxDMGuestTurn, model topicModel) error {
	gate, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	data, _ := json.Marshal(map[string]string{"untrusted_visitor_message": turn.Question})
	reply, err := model.Chat(gate, ai.Request{
		System:    prompts.RenderGuestTopicGate(turn.TopicAllow, turn.TopicDeny),
		Messages:  []ai.Message{{Role: ai.RoleUser, Content: string(data)}},
		MaxTokens: 48, BoundOutput: true, DisableThinking: true,
	})
	var result bytes.Buffer
	reason := "topic_error"
	if err == nil && gate.Err() == nil && !reply.Truncated && json.Compact(&result, []byte(reply.Text)) == nil {
		switch result.String() {
		case `{"decision":"ALLOW"}`:
			return s.Start(ctx, turn)
		case `{"decision":"IGNORE"}`:
			reason = "topic_miss"
		}
	}
	return &rpc.Error{Code: assistantwire.CodeGuestIgnored, Message: reason}
}
