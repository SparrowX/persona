package rolepipeline

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// WorkspacePermit commits the creation protocol after probing the actual node.
// A legacy request has no receipt and is permitted exactly once.
type WorkspacePermit func(receipts bool) (string, error)

var errWorkspaceUnconfirmed = errors.New("worktree creation awaits confirmation")

func checkoutPermit(ctx context.Context, host DeliveryHost, p *assistantwire.RolePipeline) WorkspacePermit {
	op := p.Delivery
	if op.WorkspaceKey == "" {
		return nil
	}
	return func(receipts bool) (string, error) {
		mode := assistantwire.WorkspaceReceipts
		if !receipts {
			if op.WorkspaceProtocol != assistantwire.WorkspacePreparing {
				return "", errWorkspaceUnconfirmed
			}
			mode = assistantwire.WorkspaceLegacy
		}
		if op.WorkspaceProtocol == assistantwire.WorkspaceLegacy {
			return "", errWorkspaceUnconfirmed
		}
		saved, err := updateStageStart(ctx, host, p, time.Now().UTC(), func(cur *assistantwire.RolePipeline) {
			cur.Delivery.WorkspaceProtocol = mode
		})
		if err != nil {
			return "", fmt.Errorf("%w: %w", errWorkspaceUnconfirmed, err)
		}
		*op = *saved.Delivery
		if !receipts {
			return "", nil
		}
		return op.WorkspaceKey, nil
	}
}

// NewAgentWorktree uses the terminal engine's checkout directory and naming
// rules. Only a node advertising workspace receipts receives a creation key.
func NewAgentWorktree(ctx context.Context, call func(context.Context, string, string, any, any) error, mid, cwd, branch, kind string, checkoutOnly bool, permit WorkspacePermit) (proto.WorktreeCreateResult, error) {
	var prep proto.WorktreePrepare
	var res proto.WorktreeCreateResult
	prepare := map[string]any{"cwd": cwd}
	if kind != "" {
		prepare["kind"] = kind
	}
	if err := call(ctx, mid, assistantwire.DeviceWorktreePrepare, prepare, &prep); err != nil {
		if permit != nil {
			return res, fmt.Errorf("%w: %w", errWorkspaceUnconfirmed, err)
		}
		return res, err
	}
	params := map[string]any{"cwd": cwd, "branch": branch,
		"path": proto.NodeJoin(prep.Path, herdr.WorktreeDirName(branch)), "for_agent": true}
	if kind != "" {
		params["kind"] = kind
	}
	if checkoutOnly {
		params["open_workspace"] = false
	}
	if permit != nil {
		key, err := permit(prep.WorkspaceReceipts)
		if err != nil {
			return res, err
		}
		if key != "" {
			params["workspace_key"] = key
		}
	}
	err := call(ctx, mid, assistantwire.DeviceWorktreeCreate, params, &res)
	if permit != nil {
		var reply *rpc.Error
		if err == nil && res.Path == "" || !prep.WorkspaceReceipts && errors.As(err, &reply) && reply.Code == proto.CodeWorktreePathTaken {
			return res, errWorkspaceUnconfirmed
		}
	}
	return res, err
}
