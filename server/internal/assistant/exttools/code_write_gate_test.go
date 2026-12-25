package exttools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/mcpdedup"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func testCodeWriteRequest(t *testing.T, name string) mcpdedup.Request {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"session_id": "s1", "op_id": "op-1", "name": name,
		"assistant": true, "code_write_hash": "1234567890abcdef",
	})
	if err != nil {
		t.Fatal(err)
	}
	req, err := mcpdedup.DecodeRequest(raw)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func TestDenyCodeWriteExplainsModeAndUnsupportedTool(t *testing.T) {
	ctx := context.Background()
	facts := CodeWriteFacts{
		level: assistantwire.CodeModeLevelWrite, assistant: true,
	}

	if got := DenyCodeWrite(ctx, "server", testCodeWriteRequest(t, "owner_action_prepare"), facts, nil); got != "" {
		t.Fatalf("plan preparation must stay allowed, got %q", got)
	}

	facts.level = assistantwire.CodeModeLevelRead
	reason := DenyCodeWrite(ctx, "server", testCodeWriteRequest(t, "task_update"), facts, nil)
	if !strings.Contains(reason, `"read"`) || !strings.Contains(reason, "requestWrite") {
		t.Fatalf("read-mode reason should name the mode and entry point: %q", reason)
	}

	facts.level = assistantwire.CodeModeLevelWrite
	reason = DenyCodeWrite(ctx, "server", testCodeWriteRequest(t, "kb_update"), facts, nil)
	for _, want := range []string{"kb_update", "not supported for Code Mode writes", "tool-search/dispatch"} {
		if !strings.Contains(reason, want) {
			t.Fatalf("reason %q missing %q", reason, want)
		}
	}
}

func TestDenyCodeWriteKeepsRequestValidationAndSessionGates(t *testing.T) {
	ctx := context.Background()
	req := testCodeWriteRequest(t, "task_update")
	facts := CodeWriteFacts{level: assistantwire.CodeModeLevelWrite}

	// A hash alone does not make the request valid; the caller is not marked
	// assistant in this facts fixture. Validation must fail first and avoid
	// treating the session as an allowed write path.
	raw, err := json.Marshal(map[string]any{
		"session_id": "s1", "op_id": "op-1", "name": "task_update",
		"assistant": true, "code_write_hash": "short",
	})
	if err != nil {
		t.Fatal(err)
	}
	invalidReq, err := mcpdedup.DecodeRequest(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got := DenyCodeWrite(ctx, "server", invalidReq, facts, nil); !strings.Contains(got, "invalid or not bound") {
		t.Fatalf("invalid request reason = %q", got)
	}
	facts.assistant = false
	if got := DenyCodeWrite(ctx, "server", req, facts, nil); !strings.Contains(got, "attested owner assistant") {
		t.Fatalf("caller reason = %q", got)
	}
}
