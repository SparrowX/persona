package collab

import (
	"context"
	"fmt"

	"github.com/nwverse/persona/server/internal/collabwire"
)

// Another round is the owner's decision (#18605, decision 1). The chair only suggests: Executor.Advise asks it for its
// view, which is posted as an ordinary message and decides nothing. RFC section 2.2's limits hold for the owner too.

// NextRoundOffer says whether run may go another round now, and if not, which limit stands in the way. It is nil while
// the question does not arise: the run is not a roundtable waiting for the owner.
func (e *Engine) NextRoundOffer(ctx context.Context, run collabwire.GroupRun) (*collabwire.NextRoundOffer, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !awaitsOwner(run) {
		return nil, nil
	}
	limit, err := e.roundLimitLocked(ctx, run)
	if err != nil {
		return nil, err
	}
	return &collabwire.NextRoundOffer{Available: limit == "", Limit: limit}, nil
}

// awaitsOwner: every member spoke this round, and nobody holds a turn.
func awaitsOwner(run collabwire.GroupRun) bool {
	return run.Policy.Mode == collabwire.RunPolicyModeRoundtable && run.Status == collabwire.GroupRunStatusRunning &&
		run.StopReason == "" && run.RoundtablePhase == collabwire.RoundtablePhaseFeedbackWindow && run.ActiveTurn == nil
}

// roundLimitLocked is the limit another round would break, or "": the run's time, the budget, the number of rounds, or
// consecutive rounds without new evidence, the current one included. Evidence is what members cite and what the owner
// notes on a message of that round.
func (e *Engine) roundLimitLocked(ctx context.Context, run collabwire.GroupRun) (collabwire.RunStopReason, error) {
	now := e.now()
	if due := afterOwnerWait(run, now).DeadlineAt; !due.IsZero() && !now.Before(due) {
		return collabwire.RunStopReasonTimeoutGuardrail, nil
	}
	if spent, err := e.budgetSpentLocked(ctx, run.GroupID, run.ID, now); err != nil {
		return "", err
	} else if spent {
		return collabwire.RunStopReasonCausalBudgetExhausted, nil
	}
	if run.Policy.MaxRounds > 0 && run.CurrentRound >= run.Policy.MaxRounds {
		return collabwire.RunStopReasonMaxRoundsReached, nil
	}
	msgs, err := e.listRunMessagesLocked(ctx, run.GroupID, run.ID)
	if err != nil {
		return "", err
	}
	if run.Policy.MaxNoEvidenceRounds > 0 && countRoundEvidence(msgs, run.CurrentRound) == 0 &&
		run.ConsecutiveNoEvidenceRounds+1 >= run.Policy.MaxNoEvidenceRounds {
		return collabwire.RunStopReasonNoNewEvidence, nil
	}
	return "", nil
}

// NextRound opens another round of runID for the owner, in order when it names one (every id must be a speaker of this
// roundtable), else in the usual order. A limit refuses it and leaves the roundtable waiting, so the owner can still
// ask for the summary.
func (e *Engine) NextRound(ctx context.Context, groupID collabwire.GroupID, runID collabwire.GroupRunID, actorID collabwire.ParticipantID, order []collabwire.ParticipantID) (collabwire.GroupRun, error) {
	defer e.lock()()
	actor, ok, err := e.store.GetMember(ctx, groupID, actorID)
	if err != nil {
		return collabwire.GroupRun{}, err
	}
	if !ok || actor.Role != collabwire.GroupMemberRoleOwner {
		return collabwire.GroupRun{}, ErrUnauthorizedSpeaker
	}
	run, ok, err := e.store.GetRun(ctx, runID)
	if err != nil {
		return collabwire.GroupRun{}, err
	}
	if !ok || run.GroupID != groupID {
		return collabwire.GroupRun{}, fmt.Errorf("%w: run %s", ErrNotFound, runID)
	}
	if !awaitsOwner(run) {
		return collabwire.GroupRun{}, fmt.Errorf("%w: run %s is not waiting for the owner", ErrInvalidTransition, runID)
	}
	if limit, err := e.roundLimitLocked(ctx, run); err != nil {
		return collabwire.GroupRun{}, err
	} else if limit != "" {
		return collabwire.GroupRun{}, fmt.Errorf("%w: %s", ErrGuardrailTripped, limit)
	}
	if len(order) > 0 {
		members, err := e.store.ListMembers(ctx, groupID)
		if err != nil {
			return collabwire.GroupRun{}, err
		}
		if got := e.policies[collabwire.RunPolicyModeRoundtable].Schedule(run, members, order); len(got) != len(order) {
			return collabwire.GroupRun{}, fmt.Errorf("%w: the order may name each speaker of this roundtable once", ErrInvalidInput)
		}
	}
	var next collabwire.GroupRun
	err = e.commitTurnChange(func() (err error) {
		next, err = e.chairEvaluateLocked(ctx, collabwire.ChairDecisionRequest{GroupID: groupID, RunID: runID, ChairID: actorID, NextSpeakerOrder: order}, "")
		return err
	})
	if err != nil {
		return collabwire.GroupRun{}, err
	}
	return next, nil
}

// commitAdvice posts the chair's suggestion and gives the decision back to the owner.
func (e *Engine) commitAdvice(ctx context.Context, permit collabwire.TurnPermit, text string, tokens int) error {
	defer e.lock()()
	return e.commitTurnChange(func() error {
		if err := e.releaseChairLocked(ctx, permit); err != nil {
			return err
		}
		chair, ok, err := e.store.GetMember(ctx, permit.GroupID, permit.SpeakerID)
		if err != nil {
			return err
		}
		if !ok {
			return ErrNotGroupMember
		}
		if _, err := e.chargeBudgetLocked(ctx, permit.GroupID, permit.RunID, tokens, e.now()); err != nil {
			return err
		}
		return e.postAdviceLocked(ctx, permit, collabwire.GroupMessage{SenderID: chair.ParticipantID, SenderName: chair.DisplayName,
			SenderKind: chair.Kind, Kind: collabwire.GroupMessageKindStatement, Text: text, TurnID: permit.TurnID})
	})
}

// dropAdvice gives the decision back to the owner when no suggestion came. The roundtable goes on waiting; reason, when
// there is one to tell, is noted in the group.
func (e *Engine) dropAdvice(ctx context.Context, permit collabwire.TurnPermit, reason collabwire.RunStopReason) error {
	defer e.lock()()
	return e.commitTurnChange(func() error {
		if err := e.releaseChairLocked(ctx, permit); err != nil {
			return err
		}
		if reason == collabwire.RunStopReasonDispatchDenied {
			// The owner declined it: they know, so nothing is said. Their other clients still wait for the chair.
			e.emit(collabwire.CollabEvent{Kind: collabwire.CollabEventKindPhaseChanged, GroupID: permit.GroupID, RunID: permit.RunID,
				TurnID: permit.TurnID, Epoch: permit.Epoch, Detail: "chair suggestion declined", At: e.now()})
			return nil
		}
		return e.postAdviceLocked(ctx, permit, collabwire.GroupMessage{SenderID: "system", SenderName: "Collab Guardrail",
			SenderKind: collabwire.ParticipantKindPersonaAgent, Kind: collabwire.GroupMessageKindSystem,
			Text: fmt.Sprintf("The chair could not make a suggestion: %s", reason)})
	})
}

func (e *Engine) releaseChairLocked(ctx context.Context, permit collabwire.TurnPermit) error {
	run, ok, err := e.store.GetRun(ctx, permit.RunID)
	if err != nil {
		return err
	}
	if !ok || run.Status != collabwire.GroupRunStatusRunning || run.ActiveTurn == nil || !collabwire.PermitMatches(*run.ActiveTurn, permit) {
		return ErrStaleTurnPermit
	}
	run.ActiveTurn, run.UpdatedAt = nil, e.now()
	return e.store.PutRun(ctx, run)
}

func (e *Engine) postAdviceLocked(ctx context.Context, permit collabwire.TurnPermit, m collabwire.GroupMessage) error {
	m.ID, m.GroupID, m.RunID = collabwire.GroupMessageID(e.nextID("msg")), permit.GroupID, permit.RunID
	m.Round, m.Epoch, m.Revision, m.CreatedAt = permit.Round, permit.Epoch, 1, e.now()
	stored, _, err := e.store.AppendMessage(ctx, m)
	if err != nil {
		return err
	}
	e.emit(collabwire.CollabEvent{Kind: collabwire.CollabEventKindMessageAppended, GroupID: m.GroupID, RunID: m.RunID,
		MessageID: stored.ID, Epoch: m.Epoch, At: m.CreatedAt})
	return nil
}
