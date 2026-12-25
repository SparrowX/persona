package devicewire

import (
	"errors"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/proto"
)

// WorktreeCreateParams is worktree.create's request (worktree.go): Composer asks for the composer's variant, AutoName for
// a host-generated branch and path, ParentWorkspaceID is independent of the Git source.
type WorktreeCreateParams struct {
	Composer          bool                  `json:"composer"`
	Kind              string                `json:"kind"`
	WorkspaceID       proto.PaneWorkspaceID `json:"workspace_id"`
	Cwd               string                `json:"cwd"`
	Branch            string                `json:"branch"`
	Path              string                `json:"path"`
	ParentWorkspaceID proto.PaneWorkspaceID `json:"parent_workspace_id"`
	AutoName          bool                  `json:"auto_name"`
	// ForAgent: the assistant makes this worktree for an Agent it starts there, so its first shell is Persona's
	// (finished_close.go, #10624). The user's "New worktree…" never sends it.
	ForAgent bool `json:"for_agent"`
	// OpenWorkspace defaults to true. A grouped herdr or Orca task sets false for a checkout whose Agent tab opens in the
	// task's shared workspace instead (#4786).
	OpenWorkspace *bool `json:"open_workspace,omitempty"`
	// WorkspaceKey identifies a fixed-path checkout, independently of the worker launch.
	WorkspaceKey string `json:"workspace_key,omitempty"`
}

// ValidateWorkspaceKey runs before dispatch to the composer or automatic
// naming path. Only the fixed-path Agent operation supports a durable key.
func (in WorktreeCreateParams) ValidateWorkspaceKey() error {
	if in.WorkspaceKey != "" && (!in.ForAgent || in.Composer || in.AutoName || in.WorkspaceID != "" ||
		in.Cwd == "" || in.ParentWorkspaceID != "" || !filepath.IsAbs(in.Path) || filepath.Clean(in.Path) != in.Path) {
		return errors.New("invalid fixed worktree request")
	}
	return nil
}
