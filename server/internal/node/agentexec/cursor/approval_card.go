package cursor

import (
	"encoding/json"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// BuildApprovalCard turns a readable Cursor approval prompt into the permission Interaction the chat lists.
// agentKey is the node's agent type key (e.g. "cursor"); approvalID is the session+rev approval id the node tracks;
// hookedCommand is the command the pane's hook reported (empty when none); createdAt is the tracker's first-seen
// time for that id. The node supplies the localized language and the pane/title/cwd placement.
func BuildApprovalCard(lang i18n.Lang, agentKey, session, title, cwd, approvalID string, d *screen.CursorApproval, hookedCommand string, createdAt, now time.Time) proto.Interaction {
	command := d.Command()
	if hookedCommand != "" && cursorSameCommand(hookedCommand, d.Command()) {
		command = hookedCommand
	}
	tool := "Cursor"
	switch d.Kind() {
	case "shell":
		tool = "Bash"
	case "write":
		tool = "Write"
	case "mcp":
		tool = "MCP"
	}
	summary := command
	if summary == "" {
		summary = d.Question()
	}
	input, _ := json.Marshal(map[string]string{"title": d.Question(), "command": command, "detail": d.Detail()})
	ix := proto.Interaction{
		ID: approvalID, SessionID: session, SessionTitle: title, Cwd: cwd, Kind: proto.IxPermission,
		CreatedAt: createdAt.UTC(), ExpiresAt: now.Add(24 * time.Hour).UTC(),
		ToolName: tool, ToolInput: input, Summary: summary, Reason: d.Detail(), Agent: agentKey,
	}
	if _, _, ok := d.Option(screen.CursorAlways); ok {
		ix.AlwaysLabel = i18n.T(lang, "node-cursor.approval_always")
	}
	return ix
}

// ApprovalID returns the stable permission interaction identifier for a Cursor approval box.
func ApprovalID(session, rev string) string {
	return cursorApprovalID(session, rev)
}

// ResolveApprovalOption selects the Cursor terminal approval role and option key for an
// allow/always decision, falling back from always to allow-once when the box offers no allowlist key.
func ResolveApprovalOption(d *screen.CursorApproval, allow, always bool) (role, key, label string, ok bool) {
	role = screen.CursorDecline
	switch {
	case allow && always:
		role = screen.CursorAlways
		if _, _, has := d.Option(role); !has {
			role = screen.CursorAllow
		}
	case allow:
		role = screen.CursorAllow
	}
	key, label, ok = d.Option(role)
	return role, key, label, ok
}
