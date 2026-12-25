package wa

import (
	"context"
	"time"
)

func (s hubSession) completedAfter(joined, now time.Time) bool {
	if joined.IsZero() || s.Status != "done" || s.Rev <= 0 || !s.UpdatedAt.After(joined) || s.UpdatedAt.After(now) {
		return false
	}
	// Leave conflicting or unfamiliar display states to the ordinary sweep.
	if s.State != "unread" && s.State != "idle" && s.State != "done" {
		return false
	}
	return !s.busy() && s.TurnError == "" && !s.WokeByTask &&
		len(s.Undelivered) == 0 && len(s.Queued) == 0 && s.QueuedRelayed == 0
}

// During startup, do not backfill history, infer an input by quoting its
// text, or advance any grace timer. Recheck the full row after reading the
// turn because the summary omits queue entries and can become stale.
func (a *agentRunner) readCompletedStartup(ctx context.Context, r *AgentRun, before hubSession, joined, now time.Time) ([]hubTurnItem, sweepTurnResult, bool) {
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	items, _, err := a.fetchSweepPage(cctx, r, 1, 0)
	if err != nil {
		return nil, sweepTurnResult{}, false
	}
	tr := extractSweepTurn(items, r, false, false)
	if !tr.provesStartupAnswer(items, r.ClientMsgID, joined, before.UpdatedAt) {
		return nil, sweepTurnResult{}, false
	}
	after, ok := a.fetchSessionDetail(cctx, r)
	if !ok || !after.completedAfter(joined, now) || before.Rev != after.Rev || !before.UpdatedAt.Equal(after.UpdatedAt) || a.supersededByNewerRun(r) {
		return nil, sweepTurnResult{}, false
	}
	return items, tr, true
}

func (tr sweepTurnResult) provesStartupAnswer(items []hubTurnItem, clientID string, joined, updated time.Time) bool {
	answer := tr.answerItem
	if !tr.anchored || tr.hasNextUserTurn || tr.pendingBackground || answer == nil || !answer.finalText() || nativeFailureText(answer.Text) ||
		answer.ID == "" || answer.FullSize != 0 || (answer.Stored != nil && !answer.Stored.Complete) ||
		!answer.TS.After(joined) || answer.TS.After(updated) || len(items) < 2 || clientID == "" {
		return false
	}
	var input *hubTurnItem
	for i := range items {
		if isSweepUserPrompt(items[i]) {
			if input != nil || items[i].ClientMsgID != clientID || items[i].Withdrawn || items[i].Wake {
				return false
			}
			input = &items[i]
		}
	}
	if input == nil || input.ID == "" || input.Seq <= 0 || input.Seq >= answer.Seq {
		return false
	}
	last := &items[len(items)-1]
	if last == answer {
		return true
	}
	// A native end marker may follow the answer only for this exact input.
	return last.Kind == "turn_duration" && last.TurnDuration != nil &&
		last.TurnDuration.UserItemID == input.ID && &items[len(items)-2] == answer
}
