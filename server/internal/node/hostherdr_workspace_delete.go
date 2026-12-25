package node

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/proto"
)

type herdrWorkspaceDeletion struct {
	host      *herdrHost
	route     herdrRoute
	workspace host.Space
	panes     string
	socket    os.FileInfo
	closeOnly bool
	branch    string
	common    string
}

func (n *Node) inspectHerdrDeletion(ctx context.Context, id string, closeOnly bool) (*herdrWorkspaceDeletion, localws.WorktreeDeleteSnapshot, error) {
	var zero localws.WorktreeDeleteSnapshot
	h, err := n.hostOfKind(host.Herdr)
	if err != nil {
		return nil, zero, err
	}
	hh, ok := h.(*herdrHost)
	if !ok {
		return nil, zero, localws.WorktreeUnsupported(host.Herdr)
	}
	route, err := hh.Target(ctx, id)
	if err != nil {
		return nil, zero, err
	}
	layout, err := hh.Snapshot(ctx)
	if err != nil {
		return nil, zero, err
	}
	var spaces []host.Space
	var panes []string
	if layout != nil {
		for _, space := range layout.Spaces {
			if space.ID == id {
				spaces = append(spaces, space)
			}
		}
		for _, pane := range layout.Panes {
			if pane.WorkspaceID == id {
				panes = append(panes, pane.PaneID+"\x00"+pane.SessionID()+"\x00"+pane.Cwd)
			}
		}
	}
	if len(spaces) != 1 {
		return nil, zero, localws.ComposerError(ctx, "preview_stale")
	}
	slices.Sort(panes)
	if real := n.sessionWorkspaceCwd(spaces[0].Cwd); real != "" {
		spaces[0].Cwd = real
	}
	target := &herdrWorkspaceDeletion{host: hh, route: route, workspace: spaces[0], panes: strings.Join(panes, "\n"), closeOnly: closeOnly}
	if route.Client().Socket != "" {
		// The CLI can reach servers whose socket is unavailable to this client.
		target.socket, _ = os.Stat(route.Client().Socket)
	}
	if closeOnly {
		return target, zero, nil
	}
	path := target.workspace.Cwd
	if !filepath.IsAbs(path) {
		return nil, zero, localws.ComposerError(ctx, "identity_unavailable")
	}
	if err := n.localWorkspace().GuardBackendDeletion(path); err != nil {
		return nil, zero, err
	}
	top, err := git(ctx, path, "rev-parse", "--show-toplevel")
	if err != nil || realPath(strings.TrimSpace(top)) != realPath(path) {
		return nil, zero, localws.ComposerError(ctx, "main_checkout")
	}
	snap, err := localws.InspectWorktreeDeletion(ctx, path, false)
	if err != nil {
		return nil, zero, err
	}
	branch, err := git(ctx, path, "branch", "--show-current")
	if err != nil {
		return nil, zero, err
	}
	target.branch = strings.TrimSpace(branch)
	target.common, err = localws.AbsGit(ctx, path, "--git-common-dir")
	if err != nil {
		return nil, zero, err
	}
	return target, snap, nil
}

func sameHerdrDeletion(x *herdrWorkspaceDeletion, xSnap localws.WorktreeDeleteSnapshot, y *herdrWorkspaceDeletion, ySnap localws.WorktreeDeleteSnapshot) bool {
	if x == nil || y == nil || x.workspace.ID != y.workspace.ID || x.workspace.Cwd != y.workspace.Cwd ||
		x.route.Client().Socket != y.route.Client().Socket || x.route.SessionName() != y.route.SessionName() || x.panes != y.panes ||
		x.closeOnly != y.closeOnly || x.branch != y.branch || x.common != y.common {
		return false
	}
	if x.socket != nil && (y.socket == nil || !os.SameFile(x.socket, y.socket)) {
		return false
	}
	if !x.closeOnly && !xSnap.SameCheckout(ySnap) {
		return false
	}
	return true
}

func (n *Node) herdrWorktreeDelete(ctx context.Context, id string, in workspaceDeletionInput) (any, error) {
	if in.CloseOnly && (in.Force || in.DeleteBranch) {
		return nil, localws.ComposerError(ctx, "folder_branch")
	}
	ws := n.localWorkspace()
	var prior *localws.DeletePreviewEntry
	var priorTarget *herdrWorkspaceDeletion
	if !in.Preview {
		var owned, revoked, dispatched bool
		var err error
		prior, owned, revoked, dispatched, err = ws.CheckHerdrDeletePreview(ctx, in.Token, in.Requester, in.RevokePreview, func(payload any) bool {
			target, ok := payload.(*herdrWorkspaceDeletion)
			return ok && target != nil && target.workspace.ID == id && target.closeOnly == in.CloseOnly
		})
		if err != nil {
			return nil, err
		}
		priorTarget = prior.Payload().(*herdrWorkspaceDeletion)
		if in.Reconcile {
			if revoked && owned {
				return proto.WorktreeDeleteResult{WorkspaceID: proto.PaneWorkspaceID(id), State: proto.WorktreeDeleteResultStatePreviewRevoked, RevokedPreviewToken: in.Token}, nil
			}
			observation := n.reconcileHerdrDeletion(ctx, priorTarget)
			// A later confirmation may win the race. RevokePreview checks again under the dispatch lock.
			observation.CanRevokePreview = owned && !dispatched && !revoked && observation.State == proto.WorktreeDeleteResultStatePresent
			return observation, nil
		}
		if revoked {
			return nil, localws.ComposerError(ctx, "preview_stale")
		}
		if dispatched {
			return nil, localws.ComposerError(ctx, "delete_dispatched")
		}
	}
	target, snap, err := n.inspectHerdrDeletion(ctx, id, in.CloseOnly)
	if err != nil {
		return nil, err
	}
	dirty := snap.Dirty()
	if in.Preview {
		requester := ""
		if !in.CloseOnly {
			requester = in.Requester
		}
		token, err := ws.RememberDeletePreview(snap, requester, target)
		if err != nil {
			return nil, err
		}
		return proto.WorktreeDeletePreview{WorkspaceID: proto.PaneWorkspaceID(id), Kind: proto.WorktreeDeletePreviewKindHerdr, HostID: "local",
			Path: target.workspace.Cwd, Branch: target.branch, Dirty: dirty, Folder: in.CloseOnly, CloseOnly: in.CloseOnly,
			PreviewToken: token}, nil
	}
	if !ws.PreviewFresh(prior) || !sameHerdrDeletion(priorTarget, prior.Snapshot(), target, snap) {
		return nil, localws.ComposerError(ctx, "preview_stale")
	}
	if dirty > 0 && !in.Force {
		return nil, localws.ComposerError(ctx, "dirty")
	}
	if err := ws.ClaimDeleteDispatch(ctx, prior); err != nil {
		return nil, err
	}

	var seeded []string
	if in.CloseOnly {
		err = target.route.Client().WorkspaceClose(ctx, target.route.PaneID())
	} else {
		ws.HarvestWorktreeTargetCache(ctx, target.workspace.Cwd)
		seeded = localws.PrepareSeededWorktreeRemoval(target.workspace.Cwd)
		err = target.route.Client().WorktreeRemove(ctx, target.route.PaneID(), in.Force)
	}
	result := n.reconcileHerdrDeletion(ctx, priorTarget)
	if err != nil {
		if result.Removed {
			return result, nil
		}
		var native *herdr.Error
		if errors.As(err, &native) && native.Code == "workspace_group_close_required" {
			return nil, refusal("worktree_herdr_children", localws.ComposerError(ctx, "herdr_children").Error(), nil)
		}
		if !in.CloseOnly && localws.RemoveSeededPaths(seeded) {
			err = target.route.Client().WorktreeRemove(ctx, target.route.PaneID(), in.Force)
			result = n.reconcileHerdrDeletion(ctx, priorTarget)
			if result.Removed {
				return result, nil
			}
		}
		if err != nil {
			return nil, err
		}
	}
	if result.Removed && !in.CloseOnly {
		ws.PruneOrphanWorktreeCacheByCommon(ctx, target.common)
		if in.DeleteBranch && target.branch != "" {
			_, err = git(ctx, target.common, "branch", "-d", target.branch)
			result.BranchDeleted = err == nil
		}
	}
	_ = n.refreshHosts(ctx, target.host)
	return result, nil
}

func (n *Node) reconcileHerdrDeletion(ctx context.Context, target *herdrWorkspaceDeletion) proto.WorktreeDeleteResult {
	result := proto.WorktreeDeleteResult{WorkspaceID: proto.PaneWorkspaceID(target.workspace.ID), State: proto.WorktreeDeleteResultStateUnknown}
	layout, err := target.host.Snapshot(ctx)
	if err != nil || layout == nil {
		return result
	}
	for _, space := range layout.Spaces {
		if space.ID == target.workspace.ID {
			result.State = proto.WorktreeDeleteResultStatePresent
			return result
		}
	}
	if !target.closeOnly {
		if _, err := os.Lstat(target.workspace.Cwd); !os.IsNotExist(err) {
			return result
		}
	}
	result.Removed, result.State = true, proto.WorktreeDeleteResultStateRemoved
	return result
}
