package agentdelivery

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

type localSettlement struct{}

// LocalConfirmation completes a previously acknowledged send. The original
// answer is already on the node, so only the local ledger and card remain.
func (r decisionAnswerReceipt) LocalConfirmation(ctx context.Context) (context.Context, bool) {
	if r.Unsettled() && r.phase() == proto.SessionDeliveryDelivered && r.ProbeMachine != "" && r.ProbeSession != "" && r.ProbeID != "" {
		return context.WithValue(ctx, localSettlement{}, true), true
	}
	return ctx, false
}

func (r *decisionAnswerReceipt) needsContinuation() bool {
	return r != nil && !r.OwnershipBlocked && r.Delivery == "sent" && r.Attestation == nil &&
		r.DecisionBlock != "" && r.DecisionBlock != "none" && !strings.HasPrefix(r.DecisionBlock, "inactive/")
}

// MayResume keeps session checks out of a local settlement. A later sweep
// verifies the original recipient and block before consuming the obligation.
func (r *decisionAnswerReceipt) MayResume(ctx context.Context) bool {
	return r.needsContinuation() && ctx.Value(localSettlement{}) == nil
}
