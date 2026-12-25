// Wave 12-3 Codex thread wire builders. The connection owns send state and
// locks; these pure builders construct the app-server input array and the
// native sandbox payload.
package assistant

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/nodekit"
)

// W123CodexBoundaryTurnPolicies supplies the write-boundary sandbox policy
// for a turn. A nil/empty policy means no explicit roots.
type W123CodexBoundaryTurnPolicies interface {
	BoundaryTurnPolicy(ctx context.Context) (json.RawMessage, error)
}

// W123BuildCodexInput builds the JSON input array for a Codex turn/steer:
// skills first, then the optional live context, the user text (unless empty
// with no images), and saved local image paths.
func W123BuildCodexInput(live, text string, skills []assistantskills.Entry, imagePaths []string) json.RawMessage {
	input := []map[string]any{}
	for _, skill := range skills {
		input = append(input, map[string]any{"type": "skill", "name": skill.Name, "path": skill.Path})
	}
	if live != "" {
		input = append(input, map[string]any{"type": "text", "text": live, "text_elements": []any{}})
	}
	if strings.TrimSpace(text) != "" || len(imagePaths) == 0 {
		input = append(input, map[string]any{"type": "text", "text": text, "text_elements": []any{}})
	}
	for _, p := range imagePaths {
		input = append(input, map[string]any{"type": "localImage", "path": p})
	}
	b, _ := json.Marshal(input)
	return b
}

// W123CodexTurnPayload projects a native Codex turn policy into the approval
// name and JSON sandbox object.
func W123CodexTurnPayload(policy codex.Turn) (approval string, sandbox json.RawMessage) {
	approval, s := policy.ProjectTurn()
	sandboxMap := map[string]any{"type": s.Type}
	if s.NetworkAccess != nil {
		sandboxMap["networkAccess"] = *s.NetworkAccess
	}
	if s.WritableRoots != nil {
		sandboxMap["writableRoots"] = *s.WritableRoots
		sandboxMap["excludeSlashTmp"] = *s.ExcludeSlashTmp
		sandboxMap["excludeTmpdirEnvVar"] = *s.ExcludeTmpdirEnvVar
	}
	b, _ := json.Marshal(sandboxMap)
	return approval, b
}

// W123CodexTurnParams builds the thread/start params for a turn after the
// caller has finalized mode, effort and model and checked the model effort.
func W123CodexTurnParams(
	ctx context.Context,
	boundary W123CodexBoundaryTurnPolicies,
	threadID string,
	input json.RawMessage,
	model, effort, mode, memDir string,
	isRouter, writeBoundary bool,
	permissions codex.ThreadPermissions,
) (json.RawMessage, error) {
	params := map[string]any{"threadId": threadID}
	var inputValue any
	_ = json.Unmarshal(input, &inputValue)
	params["input"] = inputValue
	if isRouter {
		nodekit.ApplyCodexRouterTurn(params)
	} else if approval, sandboxRaw := W123CodexTurnPayload(permissions.ForTurn(mode, memDir)); approval != "" {
		var sandbox map[string]any
		_ = json.Unmarshal(sandboxRaw, &sandbox)
		params["approvalPolicy"], params["sandboxPolicy"] = approval, sandbox
	}
	if writeBoundary && !codex.ModeIsReadOnly(mode) { // a read-only turn writes nothing: no roots to look up
		params["approvalPolicy"], params["approvalsReviewer"] = "on-request", "user"
		if policyRaw, err := boundary.BoundaryTurnPolicy(ctx); err != nil {
			return nil, err
		} else if len(policyRaw) > 0 {
			var sandbox map[string]any
			if err := json.Unmarshal(policyRaw, &sandbox); err == nil && len(sandbox) > 0 {
				params["approvalPolicy"], params["sandboxPolicy"] = "on-request", sandbox
			}
		}
	}
	if model != "" {
		params["model"] = model
	}
	if effort != "" && effort != modelpool.EffortAuto { // auto: the model's own default, which is no effort at all for Codex
		params["effort"] = effort
	}
	return json.Marshal(params)
}
