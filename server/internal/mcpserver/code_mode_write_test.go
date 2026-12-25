package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/codemode"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestCodeModeWriteHookReturnsRegisteredApproval(t *testing.T) {
	for _, tc := range []struct {
		name string
		tool string
		res  proto.ToolResult
		want string
	}{
		{"completed-task-update", "task_update", proto.TextResult(`{"ok":true}`, false), `"pending":false`},
		{"approval-task-update", "task_update", proto.ToolResult{PendingApproval: &proto.MCPApprovalReceipt{ApprovalID: "ix_1", OpID: "op_1"}}, `"approval_id":"ix_1"`},
		{"unknown-legacy-alias", "todo_update", proto.TextResult("interrupted", true), `"code":"write_result_unknown"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hook := codeModeWriteHook{call: func(_ context.Context, tool string, raw json.RawMessage) (proto.ToolResult, error) {
				if tool != tc.tool || string(raw) != `{"id":"todo_1"}` {
					t.Fatalf("unexpected call %s %s", tool, raw)
				}
				return tc.res, nil
			}}
			catalog := []codemode.ToolSpec{codemode.NewToolSpec(tc.tool, "write", "update a task")}
			exec := codemode.NewExecutor(nil, catalog, codemode.WithWriteHook(hook))
			out, err := exec.Execute(t.Context(), codemode.NewRequest(`return requestWrite("`+tc.tool+`", {id:"todo_1"});`))
			if err != nil || !strings.Contains(string(out.JSON()), tc.want) {
				t.Fatalf("execute = %s, err=%v, want %s", out.JSON(), err, tc.want)
			}
		})
	}
}

// The prompt tells scripts to ask tools.writeTargets(), so it has to answer
// whichever lists the connected manager knows how to announce.
func TestWriteTargetsAcrossManagerVersions(t *testing.T) {
	t.Setenv("PERSONA_ASSISTANT", "1")
	t.Setenv("PERSONA_SESSION_ID", "owner")
	t.Setenv("PERSONA_GUEST", "")
	t.Setenv("PERSONA_TOOL_SET", "")
	original := dialNode
	t.Cleanup(func() { dialNode = original })
	writes, plans := []string{"message_send", "task_update"}, []string{"task_update"}
	for _, tc := range []struct {
		name          string
		writes, plans *[]string
		want          string
	}{
		{"announces neither", nil, nil, `"plan_add":null,"request_write":null`},
		{"announces writes only", &writes, nil, `"plan_add":null,"request_write":["message_send","task_update"]`},
		{"announces both", &writes, &plans, `"plan_add":["task_update"],"request_write":["message_send","task_update"]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dialNode = func(_ context.Context, req any) ([]byte, error) {
				if m := req.(map[string]any); m["kind"] != "mcp.tools" {
					t.Errorf("unexpected host call %v", m["kind"])
				}
				return json.Marshal(assistantwire.MCPLocalToolsReply{Session: "owner", MCPToolsReply: assistantwire.MCPToolsReply{
					Tools:    []proto.Tool{{Name: "task_update", Access: proto.ToolAccessWrite}, {Name: "message_send", Access: proto.ToolAccessWrite}},
					CodeMode: true, CodeModeLevel: codemode.LevelWrite, CodeModeWriteTools: tc.writes, CodeModePlanTools: tc.plans,
				}})
			}
			result, rpcErr := handleCodeExecCall(t.Context(), json.RawMessage(`{"code":"return tools.writeTargets();"}`), "outer")
			raw, err := json.Marshal(result)
			if rpcErr != nil || err != nil || result["isError"] != false ||
				!strings.Contains(strings.ReplaceAll(string(raw), `\"`, `"`), tc.want) {
				t.Fatalf("result = %s, want %s", raw, tc.want)
			}
		})
	}
}
