package agentdelivery

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistant/runtimebusy"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// A wake only makes the original recipient available. The answer uses the
// existing delivery phase and must never be part of this start request.
type decisionResume struct {
	Required  bool                       `json:"required,omitempty"`
	Submitted bool                       `json:"submitted,omitempty"`
	Ready     bool                       `json:"ready,omitempty"`
	Compact   bool                       `json:"compact,omitempty"`
	Key       proto.ResumeIdempotencyKey `json:"key,omitempty"`
	Entity    wireids.SessionID          `json:"entity,omitempty"`
}

func (r decisionResume) CanWake() bool {
	return !r.Ready && (!r.Submitted || r.Key != "")
}

// PinDecisionSession retains the task link for routing metadata and for
// deriving the original message key.
func PinDecisionSession(row proto.Session, id string) proto.Session {
	if row.SessionID != id && row.SessionID != "" {
		row.SetAliases(slices.Concat(row.Aliases(), []string{row.SessionID}))
		row.SessionID = id
	}
	return row
}

func (r decisionAnswerReceipt) recipientEntity() string {
	if r.BindingPending {
		return ""
	}
	return cmp.Or(string(r.Resume.Entity), r.ProbeSession)
}

func CanReceiveOwnerAnswer(row proto.Session) bool {
	return row.Status != proto.StatusOffline && row.Status != proto.StatusInterrupted && (row.Capabilities == nil || row.Capabilities.Send)
}

// OwnerAnswerSendableAgents treats an offline, non-sendable row as a
// possible resume target only for explicitly owner-initiated task answers.
func OwnerAnswerSendableAgents(live []proto.Session, last proto.Session, explicitAnswer bool) ([]proto.Session, proto.Session) {
	if !explicitAnswer {
		return live, last
	}
	sendable := live[:0]
	for _, row := range live {
		if CanReceiveOwnerAnswer(row) {
			sendable = append(sendable, row)
		} else if last.SessionID == "" || row.UpdatedAt.After(last.UpdatedAt) {
			last = row
		}
	}
	return sendable, last
}

func PrepareDecisionResume(ctx context.Context, machine, session, entity, msgID string) error {
	return prepareDecisionProbe(ctx, machine, session, msgID, wireids.SessionID(entity), true)
}

func HasDecisionProbe(ctx context.Context) bool {
	_, ok := ctx.Value(probeKey{}).(decisionProbe)
	return ok
}

func DecisionUsesResume(ctx context.Context) bool {
	p, ok := ctx.Value(probeKey{}).(decisionProbe)
	return ok && p.receipt.Resume.Required
}

func DecisionResumeCompaction(ctx context.Context) bool {
	p, ok := ctx.Value(probeKey{}).(decisionProbe)
	return ok && p.receipt.Resume.Compact
}

func (p decisionProbe) saveResume(resume decisionResume) error {
	next := *p.receipt
	next.Resume = resume
	if err := p.persist(p.receipt, &next); err != nil {
		return err
	}
	*p.receipt = next
	return nil
}

// ObserveDecisionResume accepts positive live evidence for the original
// recipient after a lost wake reply. An unavailable or stopped row cannot
// prove that an earlier automatic resume is safe to issue again.
func ObserveDecisionResume(ctx context.Context) error {
	p, ok := ctx.Value(probeKey{}).(decisionProbe)
	if !ok || !p.receipt.Resume.Required || p.receipt.Resume.Ready {
		return nil
	}
	resume := p.receipt.Resume
	resume.Ready = true
	return p.saveResume(resume)
}

// BindLiveDecisionResume verifies a pending binding before remembering a live wake.
func BindLiveDecisionResume(ctx context.Context, worker proto.Session) error {
	if p, ok := ctx.Value(probeKey{}).(decisionProbe); ok {
		r := p.receipt
		if err := PrepareDecisionResume(ctx, r.ProbeMachine, r.ProbeSession, DecisionEntity(worker), r.ProbeID); err != nil {
			return err
		}
	}
	return ObserveDecisionResume(ctx)
}

// StartDecisionSession commits the wake before the first resume RPC. It can
// retry an explicit non-execution, or reconcile an unresolved start by a live
// observation of the exact linked session. A start never submits the answer.
func StartDecisionSession(ctx context.Context, machine, method string, params map[string]any, compact bool,
	call func(context.Context, string, string, any, any) error,
	uncertain func(error) bool, afterWrite func(string, error) error,
) error {
	var reply struct {
		Session proto.Session `json:"session"`
	}
	p, ok := ctx.Value(probeKey{}).(decisionProbe)
	if !ok || !p.receipt.Resume.Required {
		return call(ctx, machine, method, params, &reply)
	}
	if p.receipt.BindingPending || p.receipt.OwnershipBlocked {
		return ErrDecisionResumePending
	}
	if session, _ := params["resume_session_id"].(string); session != p.receipt.ProbeSession || machine != p.receipt.ProbeMachine || params["prompt"] != nil {
		return errors.New("the decision resume target or request changed")
	}
	resume := p.receipt.Resume
	if !resume.CanWake() {
		return afterWrite(method, errors.New("the original session resume awaits confirmation"))
	}
	first := !resume.Submitted
	if first {
		resume.Submitted, resume.Compact = true, resume.Compact || compact
		// Never commit a known-unwritten key outside the node's retry
		// window. A restart after the commit must be able to use its key.
		if resume.Key == "" || decisionWakeKeyExpired(resume.Key) {
			resume.Key = proto.ResumeIdempotencyKey(proto.NewStartIdempotencyKey(time.Now()))
		}
	}
	prior := *p.receipt
	// A previous save may have committed without returning a receipt.
	if err := p.saveResume(resume); err != nil {
		return afterWrite(method, err)
	}
	params = maps.Clone(params)
	params["resume_session_id"] = p.receipt.recipientEntity()
	keyed := maps.Clone(params)
	keyed["resume_key"] = resume.Key
	if err := p.dispatchStillCurrent(ctx, prior); err != nil {
		return err
	}
	err := call(ctx, machine, devicewire.MethodResumeSessionOnce, keyed, &reply)
	if first && decisionWakeKeyRefused(err) {
		// The node can reach the age boundary first. Its refusal also
		// proves this call did not dispatch, so one fresh key is safe.
		resume.Key = proto.ResumeIdempotencyKey(proto.NewStartIdempotencyKey(time.Now()))
		if err := p.saveResume(resume); err != nil {
			return afterWrite(method, err)
		}
		keyed["resume_key"] = resume.Key
		if err := p.dispatchStillCurrent(ctx, prior); err != nil {
			return err
		}
		err = call(ctx, machine, devicewire.MethodResumeSessionOnce, keyed, &reply)
	}
	if first && resumeMethodMissing(err) {
		// Old nodes positively refused the new RPC. Record the downgrade
		// before the one unkeyed start. A later missing-method response cannot
		// authorize a downgrade of an already submitted keyed operation.
		resume.Key = ""
		if err := p.saveResume(resume); err != nil {
			return afterWrite(method, err)
		}
		if err := p.dispatchStillCurrent(ctx, prior); err != nil {
			return err
		}
		err = call(ctx, machine, method, params, &reply)
	}
	if err != nil {
		_, busy := runtimebusy.Refusal(err)
		refusal, coded := errors.AsType[*rpc.Error](err)
		if busy || coded && proto.ResumeRetrySafe(refusal.Code, refusal.Data) ||
			resume.Key != "" && decisionWakeKeyRefused(err) ||
			callerror.SessionDelivery(proto.SessionSendReceipt{}, err) == proto.SessionDeliveryNotSent {
			if first {
				// This attempt could not run. An earlier uncertain attempt
				// would still prevent an unkeyed fallback.
				resume.Submitted = false
				err = errors.Join(err, p.saveResume(resume))
			}
			return afterWrite(method, err)
		}
		if !uncertain(err) && !resumeMethodMissing(err) && (callerror.Delivered(err) == "none" ||
			coded && (refusal.Code == "resume_not_allowed" || refusal.Code == proto.CodeAgentStopped)) {
			return p.refuseResume(method, err, afterWrite)
		}
		return afterWrite(method, err)
	}
	if DecisionEntity(reply.Session) != p.receipt.recipientEntity() || reply.Session.MachineID != "" && reply.Session.MachineID != machine {
		return afterWrite(method, errors.New("the resumed session was not confirmed"))
	}
	return afterWrite(method, ObserveDecisionResume(ctx))
}

func decisionWakeKeyRefused(err error) bool {
	refusal, ok := errors.AsType[*rpc.Error](err)
	return ok && refusal.Code == proto.CodeStartIdempotencyExpired
}

func decisionWakeKeyExpired(key proto.ResumeIdempotencyKey) bool {
	issued, issueErr := proto.StartIdempotencyKey(key).IssuedAt()
	return issueErr == nil && time.Since(issued) >= proto.StartIdempotencyKeep
}

func resumeMethodMissing(err error) bool {
	if err == nil {
		return false
	}
	message := "unknown method " + devicewire.MethodResumeSessionOnce
	var reply *rpc.Error
	if errors.As(err, &reply) {
		return reply.Message == message && (reply.Code == "" || reply.Code == "unknown_method" || reply.Code == "method_not_found")
	}
	return err.Error() == message
}
