package inboxcontext_test

// Tests that lived in the assistant root package although they test only this package's API (#7891).

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
)

func TestInboxReplyPolicyClassifierRejectsOtherwiseValidRouteField(t *testing.T) {
	category, reason, err := inboxcontext.StrictReplyPolicyClassifierOutput(`{"category":"ordinary_coordination","reason":"otherwise valid","route":"owner_draft"}`)
	if err == nil {
		t.Fatalf("otherwise valid classification accepted a model-supplied route: category=%q reason=%q", category, reason)
	}
	if category != "ordinary_coordination" || reason != "otherwise valid" {
		t.Fatalf("route rejection did not retain diagnostic category/reason: category=%q reason=%q err=%v", category, reason, err)
	}
}
