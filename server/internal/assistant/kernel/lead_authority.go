package kernel

import (
	"context"

	"github.com/nwverse/persona/server/internal/modapi"
)

// workspaceConfig is an unexported alias so the embedded interface promotes every frozen
// WorkspaceConfigPort method without adding an exported field record to this frozen package.
type workspaceConfig = modapi.WorkspaceConfigPort

// leadAuthority adds live direction-lead seat verification to the workspace config port a module receives.
type leadAuthority struct {
	workspaceConfig
	sameMachine func(a, b string) bool
}

// NewWorkspaceLeadAuthority wraps config with modapi.WorkspaceLeadAuthority while keeping its full port method set.
func NewWorkspaceLeadAuthority(config modapi.WorkspaceConfigPort, sameMachine func(a, b string) bool) modapi.WorkspaceConfigPort {
	return &leadAuthority{workspaceConfig: config, sameMachine: sameMachine}
}

// AuthorizeDirectionLead loads the authoritative direction view and checks the calling session against its current
// live seat, returning the manager-scoped tenure.
func (a *leadAuthority) AuthorizeDirectionLead(ctx context.Context, call modapi.ToolCall, id modapi.WorkspaceDirectionID) (modapi.WorkspaceTenureID, error) {
	view, err := a.Direction(ctx, id)
	if err != nil {
		return "", err
	}
	return AuthorizeDirectionView(view, call, a.sameMachine)
}

// AuthorizeDirectionView is the pure seat/tenure predicate over an already authoritative direction view. A missing
// seat, an ended direction, an empty caller session, a former or other-direction session or a machine mismatch fails
// with modapi.ErrWorkspaceLeadUnauthorized.
func AuthorizeDirectionView(view modapi.WorkspaceDirection, call modapi.ToolCall, sameMachine func(a, b string) bool) (modapi.WorkspaceTenureID, error) {
	if call.Session == "" {
		return "", modapi.ErrWorkspaceLeadUnauthorized
	}
	if !view.EndedAt.IsZero() || view.TenureID == "" {
		return "", modapi.ErrWorkspaceLeadUnauthorized
	}
	if view.SessionID != "" {
		// An external coding Agent occupies the seat through its own machine/session binding.
		if call.Session != view.SessionID {
			return "", modapi.ErrWorkspaceLeadUnauthorized
		}
	} else if string(call.Session) != string(view.ID) {
		// A conversation-backed direction is its own lead conversation.
		return "", modapi.ErrWorkspaceLeadUnauthorized
	}
	if host := string(view.MachineID); host != "" {
		machine := string(call.Machine)
		if machine == "" || sameMachine == nil || !sameMachine(machine, host) {
			return "", modapi.ErrWorkspaceLeadUnauthorized
		}
	}
	return view.TenureID, nil
}
