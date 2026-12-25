package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/proto"
)

// newWorktree lets the terminal engine create and list the checkout, using the dialog's naming rules.
func (s *Service) newWorktree(ctx context.Context, mid, cwd, branch string) (proto.WorktreeCreateResult, error) {
	return s.newWorktreeOn(ctx, mid, cwd, branch, "", false)
}

// kind selects the engine for both the checkout path and creation. A grouped worker only needs the checkout.
func (s *Service) newWorktreeOn(ctx context.Context, mid, cwd, branch, kind string, checkoutOnly bool) (proto.WorktreeCreateResult, error) {
	return rolepipeline.NewAgentWorktree(ctx, s.call, mid, cwd, branch, kind, checkoutOnly, nil)
}
