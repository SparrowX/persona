package exttools

import (
	"context"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/mcpdedup"
	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// CodeWriteFacts are the conversation facts the root package resolves before
// asking this component to explain a Code Mode write rejection.
type CodeWriteFacts struct {
	level      assistantwire.CodeModeLevel
	toolSet    string
	background bool
	room       bool
	guest      bool
	visitor    string
	assistant  bool
	catalog    func(context.Context, string, string, bool, bool) ([]proto.Tool, error)
}

// NewCodeWriteFacts captures the caller and session checks used by DenyCodeWrite.
func NewCodeWriteFacts(level assistantwire.CodeModeLevel, toolSet string, background, room, guest bool,
	visitor string, assistant bool, catalog func(context.Context, string, string, bool, bool) ([]proto.Tool, error),
) CodeWriteFacts {
	return CodeWriteFacts{
		level: level, toolSet: toolSet, background: background, room: room,
		guest: guest, visitor: visitor, assistant: assistant, catalog: catalog,
	}
}

// DenyCodeWrite explains why a Code Mode write is rejected, or returns "" when
// the session and tool are allowed. It does not change authorization.
func DenyCodeWrite(ctx context.Context, machine string, req mcpdedup.Request, facts CodeWriteFacts, provider Provider) string {
	if req.CodeWriteHash() == "" {
		return ""
	}
	session := req.SessionID()
	if !req.ValidCodeWrite() {
		return "The Code Mode write request is invalid or not bound to this assistant session; call the write tool directly with a fresh op id."
	}
	if !facts.level.AllowsWrite() {
		return fmt.Sprintf("Code Mode is %q in this conversation, so requestWrite is unavailable; use the normal write tool directly.", facts.level)
	}
	if facts.toolSet != "" {
		return "Code Mode writes are unavailable in this restricted tool set; use the normal write tool directly."
	}
	if origin := req.Origin(); origin != "" && origin != "user" {
		return "Code Mode writes from this conversation origin are not allowed; use the normal write tool directly."
	}
	if facts.background {
		return "Code Mode writes are unavailable in a background supervisor conversation; use the normal write tool directly."
	}
	if facts.room {
		return "Code Mode writes are unavailable in a meeting room; use the normal write tool directly."
	}
	if facts.guest {
		return "Code Mode writes are unavailable for guests; use the normal guest tool path."
	}
	if facts.visitor != "" {
		return "Code Mode writes are unavailable for visitor conversations; use the normal tool path."
	}
	if !facts.assistant {
		return "This process is not the attested owner assistant for this session; use the normal write tool from that conversation."
	}
	if req.Name() != ownercard.PrepareTool {
		_, err := CodeWriteOffer(ctx, machine, session, req.Name(), provider, facts.catalog)
		if err != nil {
			message := err.Error()
			if !strings.Contains(message, "not supported for Code Mode writes") &&
				!strings.Contains(message, "not in the current conversation") {
				message = "this tool is not available for Code Mode writes in the current session"
			}
			return fmt.Sprintf("Tool %q cannot be written through code_exec: %s. Use the normal tool outside code_exec, or the session’s offered tool-search/dispatch path.", req.Name(), message)
		}
	}
	return ""
}
