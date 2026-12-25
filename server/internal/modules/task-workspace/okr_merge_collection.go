package taskworkspace

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/modapi"
)

// This source is separately named in the owner-reviewed program. No scheduler
// or supervisor package has to interpret the workspace's collection policy.
const mergeCollectionEvent = "workspace.delivery.merged"

// A candidate is supplied only by the manager after confirming its stored
// delivery proof. Neither the UI nor a tool accepts this shape as input.
type mergeCollectionCandidate struct {
	direction modapi.WorkspaceDirectionID
	tenure    modapi.WorkspaceTenureID
	proof     modapi.WorkspaceMergeProof
}

type mergeCollectionRequest struct {
	ticket  collectionAdmission
	key     string
	landing string
}

// An event may have multiple observations of the same delivery, but it must
// resolve to one tenure before any eligibility lookup. Never pick the first
// eligible direction out of an ambiguous set.
func uniqueMergeCandidate(all []mergeCollectionCandidate) (mergeCollectionCandidate, bool) {
	var none mergeCollectionCandidate
	if len(all) == 0 {
		return none, false
	}
	first := all[0]
	if first.direction == "" || first.tenure == "" || !first.proof.CanonicalDelivery() {
		return none, false
	}
	for _, other := range all[1:] {
		a, b := first.proof, other.proof
		if other.direction != first.direction || other.tenure != first.tenure || a.Repository != b.Repository || a.PRURL != b.PRURL || a.HeadOID != b.HeadOID || a.ResultOID != b.ResultOID || !a.MergedAt.Equal(b.MergedAt) {
			return none, false
		}
	}
	return first, true
}

// prepareMergeCollection does no writes. The scheduler must atomically admit
// the resulting key for the bound task and recheck its grant at dispatch.
// A prepared request never counts as an execution or a measurement.
func (s *okrStore) prepareMergeCollection(ctx context.Context, candidates []mergeCollectionCandidate) (mergeCollectionRequest, error) {
	var none mergeCollectionRequest
	match, ok := uniqueMergeCandidate(candidates)
	if !ok || match.proof.MergedAt.After(s.now()) {
		return none, modapi.ErrScheduleNotEligible
	}
	direction, tenure := string(match.direction), string(match.tenure)
	ticket, err := s.admitCollection(ctx, direction, tenure)
	if err != nil {
		if errors.Is(err, errOKRForbidden) || errors.Is(err, modapi.ErrScheduleUnavailable) {
			return none, modapi.ErrScheduleNotEligible
		}
		return none, err
	}
	snapshot, row, err := s.cycle(ctx, direction, tenure, ticket.cycle)
	if err != nil {
		return none, err
	}
	when := match.proof.MergedAt
	if row == nil || revisionOf(row) != ticket.cycleRev || when.Before(snapshot.Cycle.PeriodStart) || !when.Before(snapshot.Cycle.PeriodEnd) {
		return none, errMergeEventWindowClosed
	}
	key := collectionKey(direction, tenure)
	live, err := s.schedules.Inspect(ctx, key)
	if err != nil {
		if errors.Is(err, modapi.ErrScheduleUnavailable) || errors.Is(err, errOKRForbidden) {
			return none, modapi.ErrScheduleNotEligible
		}
		return none, err
	}
	if live.GrantedEvent != mergeCollectionEvent || live.EventSince.IsZero() || when.Before(live.EventSince) || !live.Enabled || !live.Approved || live.OwnerKey != key || string(live.TaskID) != ticket.binding.Task || live.Generation != ticket.binding.Generation || live.Activation != ticket.activation {
		return none, modapi.ErrScheduleNotEligible
	}
	// The canonical URL already includes the repository and change number.
	// Exclude check times, wakes, task edits and poll IDs from the event identity.
	landing := string(match.proof.ResultOID)
	return mergeCollectionRequest{ticket: ticket, landing: landing, key: "merge-" + okrIDHash(match.proof.PRURL+"\x00"+landing)}, nil
}
