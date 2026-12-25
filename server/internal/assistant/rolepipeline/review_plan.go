package rolepipeline

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ReviewPlan is the pure result of planning a task_review against one pipeline snapshot. Next is nil when the
// document does not change; otherwise Next carries the exact revision it expects to replace. No store or seat state
// is touched while planning.
type reviewPlan struct {
	Previous *assistantwire.RolePipeline
	Next     *assistantwire.RolePipeline
	Expected int64
	Sync     TaskReviewSync
	// Refusal names why a rework cannot be recorded. It is non-nil with Next nil and leaves the caller to refuse the
	// ledger write before anything is committed.
	Refusal string
}

// ReviewPlan is the planned transition (an alias keeps the package's exported-record count at zero).
type ReviewPlan = reviewPlan

// HasRequestKey reports whether the pipeline already records the rework operation identified by requestKey.
func HasRequestKey(p *assistantwire.RolePipeline, requestKey string) bool {
	if p == nil || requestKey == "" {
		return false
	}
	for i := len(p.Reworks) - 1; i >= 0; i-- {
		if p.Reworks[i].RequestKey == requestKey {
			return true
		}
	}
	return false
}

// PlanTaskReview validates and plans a task_review transition without mutating the stored pipeline or settling its
// seats. It returns a ReviewPlan whose Refusal names a read-only stage without a writable producer, an exhausted
// rework budget, or an unfinished handoff; callers refuse the review before writing any ledger, feed or delivery.
func PlanTaskReview(p *assistantwire.RolePipeline, verdict, note string, checks []assistantwire.ReviewCheck, requestKey string, now time.Time) ReviewPlan {
	plan := ReviewPlan{Previous: p}
	if p == nil {
		return plan
	}
	if !p.ArchivedAt.IsZero() {
		plan.Refusal = "the collaboration pipeline is archived"
		return plan
	}
	if p.State == assistantwire.RolePipelineCancelled && verdict != TaskReviewReopened {
		return plan
	}
	if p.State == assistantwire.RolePipelineCompleted && verdict == TaskReviewCancelled {
		return plan
	}
	if verdict == "rework" && requestKey != "" && HasRequestKey(p, requestKey) {
		plan.Sync = TaskReviewSync{Rerouted: true, Dispatch: p.State == assistantwire.RolePipelineStateRework && p.Delivery == nil}
		return plan
	}
	if verdict == "rework" && p.Delivery != nil {
		plan.Refusal = "the collaboration pipeline has an unfinished stage handoff; retry review after the handoff settles; nothing was recorded"
		return plan
	}
	next := Clone(p)
	sync := SyncTaskReviewWithRequest(next, verdict, note, checks, requestKey, now)
	if sync.ReadOnlyBlocked {
		plan.Refusal = "the collaboration pipeline's read-only stage cannot receive rework and has no earlier writable producing stage; nothing was recorded"
		return plan
	}
	if sync.BudgetExhausted {
		plan.Refusal = "the collaboration pipeline has reached its rework round limit (" + strconv.Itoa(p.MaxReworkRounds) + "); ask the user with needs_user instead; nothing was recorded"
		return plan
	}
	if verdict == "rework" && (p.State == assistantwire.RolePipelineRunning || p.State == assistantwire.RolePipelineStateRework) &&
		ReadOnlyStageActive(p) && !sync.Rerouted {
		plan.Refusal = "the collaboration pipeline's read-only stage cannot receive rework; nothing was recorded"
		return plan
	}
	plan.Sync = sync
	if !sync.Changed {
		return plan
	}
	if p.Current >= 0 && p.Current < len(p.Stages) && (sync.Rerouted || isTerminalState(next)) {
		retainSeats(next, p.Stages[p.Current].VerifySeats)
	}
	plan.Next, plan.Expected = next, p.Revision
	return plan
}

// RefusalError returns the refusal named by the plan, or nil when the transition may proceed.
func (p ReviewPlan) RefusalError() error {
	if p.Refusal == "" {
		return nil
	}
	return errors.New(p.Refusal)
}

// SameLifecycleTimes compares task occurrences across a close and a reopen.
func SameLifecycleTimes(done, expectedDone, reopened, expectedReopened *time.Time) bool {
	equal := func(a, b *time.Time) bool {
		return a == nil && b == nil || a != nil && b != nil && a.Equal(*b)
	}
	return equal(done, expectedDone) && equal(reopened, expectedReopened)
}

// SyncTaskLifecycle persists a task-side transition under the caller's task writer fence and returns the saved
// document with the transition's dispatch intent. The caller must release its task writer lock before dispatching or
// releasing retired seats, because both re-enter the task membership writer. A reopened parallel stage queues the
// committed generation for asynchronous dispatch without a synchronous RPC.
func SyncTaskLifecycle(ctx context.Context, h ManagerHost, id, verdict string, now time.Time) (*assistantwire.RolePipeline, TaskReviewSync) {
	if !h.On(ctx) {
		return nil, TaskReviewSync{}
	}
	var original time.Time
	var res TaskReviewSync
	saved, _, err := Update(
		func() (*assistantwire.RolePipeline, error) { return h.LoadReadOnly(ctx, id) },
		func(p *assistantwire.RolePipeline, expected int64, at time.Time) (*assistantwire.RolePipeline, error) {
			return h.Save(ctx, p, expected, at)
		}, now, func(p *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
			res = TaskReviewSync{}
			if original.IsZero() {
				original = p.CreatedAt
			}
			if !p.CreatedAt.Equal(original) || p.CreatedAt.After(now) {
				return assistantwire.RolePipelineDecision{}, false, nil
			}
			var changed bool
			changed, res = syncTaskLifecycleSnapshot(p, verdict, now)
			return assistantwire.RolePipelineDecision{}, changed, nil
		})
	if err != nil {
		if !errors.Is(err, ErrNotFound) {
			h.Logf("task %s: synchronize collaboration pipeline lifecycle: %v", id, err)
		}
		return nil, TaskReviewSync{}
	}
	if verdict == TaskReviewReopened && PendingParallelStarts(saved) {
		h.ParallelDispatch(context.WithoutCancel(ctx), id, saved)
	}
	return saved, res
}

func syncTaskLifecycleSnapshot(p *assistantwire.RolePipeline, verdict string, now time.Time) (bool, TaskReviewSync) {
	if !p.ArchivedAt.IsZero() {
		return false, TaskReviewSync{}
	}
	if verdict == TaskReviewReopened && p.Delivery != nil {
		changed := !p.ReopenPending
		p.ReopenPending = true
		return changed, TaskReviewSync{Changed: changed}
	}
	wasPending := p.ReopenPending
	p.ReopenPending = false
	res := SyncTaskReviewDetailed(p, verdict, "", now)
	if res.Changed && isTerminalState(p) && p.Current >= 0 && p.Current < len(p.Stages) {
		retainSeats(p, p.Stages[p.Current].VerifySeats)
	}
	return res.Changed || wasPending, res
}

// CheckReviewArchive refuses task_review before materializing evidence or writing its ledger.
func CheckReviewArchive(ctx context.Context, h ManagerHost, id string) error {
	if !h.On(ctx) {
		return nil
	}
	p, err := h.LoadReadOnly(ctx, id)
	if err != nil {
		return fmt.Errorf("read the collaboration pipeline: %w", err)
	}
	if p != nil && !p.ArchivedAt.IsZero() {
		return localizedErr(ErrNotAllowed, h.Lang(ctx), "assistant-role_pipeline.reason_archived")
	}
	return nil
}
