package larkgateport

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/proto"
)

// OutboundDocPrepareToolName is the canonical MCP tool name for domain-neutral outbound document
// preparation and readback verification.
const OutboundDocPrepareToolName = "outbound_doc_prepare"

const uncoveredDocWriteRedirectMsg = "Outbound document composition is enabled (enforce). " +
	"Call `outbound_doc_prepare` first to prepare the document and obtain an `action_id` " +
	"(or pass `verbatim: true` for literal content), then rerun with " +
	"`PERSONA_OUTBOUND_ACTION_ID=<action_id> <your command>` " +
	"(reuse the same `action_id` across sequential block writes for the same document)."

// UncoveredDocWriteRedirectMessage returns the domain-neutral single-turn self-redirect guidance
// returned to an Agent when a CLI document body write lacks a valid PERSONA_OUTBOUND_ACTION_ID.
func UncoveredDocWriteRedirectMessage() string {
	return uncoveredDocWriteRedirectMsg
}

// NormalizeOutboundActionID validates and canonicalizes an opaque "obe_<32hex>" action token,
// returning "" when invalid.
func NormalizeOutboundActionID(raw string) proto.OutboundActionID {
	return normalizeValidOutboundActionID(raw)
}

// MaybeContainsCLIDocWrite is a zero-allocation fast-path prefilter for PreToolUse Bash hooks.
func MaybeContainsCLIDocWrite(toolInput json.RawMessage) bool {
	return bytes.Contains(toolInput, []byte("lark-cli"))
}

// HasUncoveredCLIDocWrite reports whether command invokes any CLI document body write without a
// valid PERSONA_OUTBOUND_ACTION_ID=obe_<32hex> in scope (inline, export, or env wrapper).
// Pure in-memory AST check with zero disk IO; non-body ops (read, fetch, comments, search,
// permissions, share, export, convert, im, mail, sheets, base, wiki metadata) always return false.
func HasUncoveredCLIDocWrite(command string) bool {
	return HasUncoveredCLIDocWriteWithActionID(command, "")
}

// HasUncoveredCLIDocWriteWithActionID evaluates HasUncoveredCLIDocWrite with an optional inherited
// PERSONA_OUTBOUND_ACTION_ID supplied from the parent process environment (e.g. wrapper scripts).
func HasUncoveredCLIDocWriteWithActionID(command string, inherited proto.OutboundActionID) bool {
	if !strings.Contains(command, "lark-cli") {
		return false
	}
	effInherited := normalizeValidOutboundActionID(string(inherited))
	for _, m := range findLarkCLIWritesDepth(command, effInherited, 0) {
		if m.isDoc && m.actionID == "" {
			return true
		}
	}
	return false
}

// DocWriteInterceptCheck holds the fail-open preconditions for Variant C1 single-turn soft
// interception on uncovered CLI document body writes.
type DocWriteInterceptCheck struct {
	mode              proto.OutboundComposeMode
	hubConnected      bool
	restrictedSession bool
	toolVisible       bool
	command           string
	inheritedActionID proto.OutboundActionID
}

// NewDocWriteInterceptCheck constructs an immutable DocWriteInterceptCheck.
func NewDocWriteInterceptCheck(
	mode proto.OutboundComposeMode,
	hubConnected bool,
	restrictedSession bool,
	toolVisible bool,
	command string,
	inheritedActionID proto.OutboundActionID,
) DocWriteInterceptCheck {
	return DocWriteInterceptCheck{
		mode:              mode,
		hubConnected:      hubConnected,
		restrictedSession: restrictedSession,
		toolVisible:       toolVisible,
		command:           command,
		inheritedActionID: inheritedActionID,
	}
}

// EvaluateDocWriteIntercept enforces Variant C1 soft self-redirect strictly when:
//  1. mode == proto.OutboundComposeModeEnforce (off and shadow fail open);
//  2. hubConnected == true (hub offline fails open);
//  3. restrictedSession == false (guest/visitor/router sessions fail open);
//  4. toolVisible == true (sessions without visibility to outbound_doc_prepare fail open);
//  5. command contains an uncovered CLI document body write (HasUncoveredCLIDocWriteWithActionID).
func EvaluateDocWriteIntercept(c DocWriteInterceptCheck) (reason string, deny bool) {
	if c.mode != proto.OutboundComposeModeEnforce || !c.hubConnected || c.restrictedSession || !c.toolVisible {
		return "", false
	}
	if !HasUncoveredCLIDocWriteWithActionID(c.command, c.inheritedActionID) {
		return "", false
	}
	return uncoveredDocWriteRedirectMsg, true
}

// IsReadOnlyPrepareMCPTool reports whether a PermissionRequest targets Persona's read-only
// outbound_doc_prepare MCP tool (either directly or wrapped inside persona_tool_call).
func IsReadOnlyPrepareMCPTool(toolName string, toolInput json.RawMessage) bool {
	if name, ok := compat.PersonaMCPTool(toolName); ok && name == OutboundDocPrepareToolName {
		return true
	}
	if inner, _, ok := compat.FoldInnerCall(toolName, toolInput); ok && compat.MCPToolIdentity(inner) == OutboundDocPrepareToolName {
		return true
	}
	return false
}
