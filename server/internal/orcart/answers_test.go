package orcart_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
)

// TakesAnswers tells whether the running Orca accepts chat prompt answers over the local socket: PersonOnly is false,
// a refusal (or structured_agent_session_unsupported on pre-1.4.321 servers before a chat exists) is true, and an
// unexpected transport failure leaves it open with an error.
func TestTakesAnswers(t *testing.T) {
	for _, tc := range []struct {
		name    string
		reply   any
		want    bool
		wantErr bool
	}{
		{"person_only", orcarttest.Refuse("invalid_argument", "Only a person using Orca desktop or mobile can answer agent session prompts."), false, false},
		{"missing_session_refusal", map[string]any{"ok": false, "refusal": map[string]any{"code": "agent_session_operation_invalid", "message": "No session"}}, true, false},
		{"pre_chat_unsupported_runtime_error", orcarttest.Refuse("runtime_error", "structured_agent_session_unsupported"), true, false},
		{"pre_chat_unsupported_code", orcarttest.Fail{Code: "structured_agent_session_unsupported"}, true, false},
		{"other_invalid_argument", orcarttest.Refuse("invalid_argument", "Missing field"), true, false},
		{"other_runtime_error", orcarttest.Refuse("runtime_error", "boom"), false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := orcarttest.New(t)
			fake.Handle("agentSession.respondToApproval", func(orcarttest.Params) any { return tc.reply })
			c := &orcart.Client{MetaPath: fake.MetaPath}
			got, err := c.TakesAnswers(t.Context())
			if (err != nil) != tc.wantErr || got != tc.want {
				t.Fatalf("TakesAnswers = (%v, %v), want (%v, err=%v)", got, err, tc.want, tc.wantErr)
			}
		})
	}
	if !orcart.PersonOnly(&orcart.Error{Code: "invalid_argument", Message: "Only a person using Orca desktop or mobile can answer agent session prompts."}) {
		t.Fatal("PersonOnly rejected the refusal sentence")
	}
	if orcart.PersonOnly(&orcart.Error{Code: "invalid_argument", Message: "Bad parameter"}) {
		t.Fatal("PersonOnly matched another invalid_argument")
	}
}
