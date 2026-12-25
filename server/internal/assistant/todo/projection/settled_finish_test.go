package projection

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A supervised task whose Agent stopped after work and whose execution axis settled back to idle carries a fresh
// completion judgment (the judge could not assess, verdict waiting, or the Agent reported done itself). It must read as
// finished work to look at, never as a task that never started (the Codex/AGY reports).
func TestSettledSupervisedFinish(t *testing.T) {
	now := stoppedRunsNow()
	finishedAt := now.Add(-30 * time.Minute)
	stoppedAt := now.Add(-time.Hour)

	settled := func(id string, record *assistantwire.TodoDisplayState) Facts {
		f := taskWithRuns(id, record, stoppedAt, [2]string{"run-1", proto.StateUnread})
		f.Supervision = &Supervision{Supervisor: "conv_main"}
		f.Check = &assistantwire.TaskCheck{Verdict: checkVerdictWaiting, Reason: "the judge model is not configured", At: finishedAt}
		return f
	}

	t.Run("judge could not assess: unseen finished work is Just finished", func(t *testing.T) {
		f := settled("todo_codex", idleRecord())
		row := readRows([]Facts{f}, now)[0]
		v := row.view
		if row.board != "pending_review" || v.Phase != assistantwire.TodoPhaseReady ||
			v.Section != assistantwire.TodoListSectionJustFinished ||
			v.Reason != assistantwire.TodoReasonFinishedUnseen || v.Seen {
			t.Fatalf("settled finish = %s/%+v, want pending_review/ready/just_finished/finished_unseen", row.board, v)
		}
		if v.Line == nil || v.Line.Key != string(assistantwire.TodoLineKeyFinished) ||
			v.Line.Args["run"] != "Run run-1" || !v.Since.Equal(finishedAt) {
			t.Fatalf("line = %+v since %v, want finished at %v led by Run run-1", v.Line, v.Since, finishedAt)
		}
	})

	t.Run("stale working section with the execution axis settled idle reads the same", func(t *testing.T) {
		record := &assistantwire.TodoDisplayState{Section: "working", Lifecycle: "open", ExecutionState: "idle"}
		f := settled("todo_stale_section", record)
		row := readRows([]Facts{f}, now)[0]
		if row.board != "pending_review" || row.view.Reason != assistantwire.TodoReasonFinishedUnseen {
			t.Fatalf("stale working section = %s/%+v, want pending_review/finished_unseen", row.board, row.view)
		}
	})

	t.Run("Agent reported done itself, newer than the check, leads with the report time", func(t *testing.T) {
		f := settled("todo_agy", idleRecord())
		reportedAt := finishedAt.Add(2 * time.Minute)
		f.Supervision.Progress = &Progress{Kind: progressKindDone, At: reportedAt}
		row := readRows([]Facts{f}, now)[0]
		if row.board != "pending_review" || !row.view.Since.Equal(reportedAt) {
			t.Fatalf("done report = %s/%+v, want pending_review since %v", row.board, row.view, reportedAt)
		}
	})

	t.Run("seen within a day stays Just finished, then settles to To do finished seen", func(t *testing.T) {
		f := settled("todo_seen_recent", idleRecord())
		seen := finishedAt.Add(5 * time.Minute)
		f.SeenAt = &seen
		row := readRows([]Facts{f}, now)[0]
		v := row.view
		if row.board != "pending_review" || v.Reason != assistantwire.TodoReasonFinishedRecent || !v.Seen ||
			!v.NextChangeAt.Equal(seen.Add(justFinishedFor)) {
			t.Fatalf("seen recently = %s/%+v, want pending_review/finished_recent", row.board, v)
		}

		oldFinish := now.Add(-30 * time.Hour)
		oldSeen := oldFinish.Add(time.Hour)
		f.Check.At = oldFinish
		f.Sessions[0].StateSince = oldFinish
		f.Sessions[0].UpdatedAt = oldFinish
		f.SeenAt = &oldSeen
		row = readRows([]Facts{f}, now)[0]
		if row.board != "todo" || row.view.Reason != assistantwire.TodoReasonFinishedSeen ||
			row.view.Line == nil || row.view.Line.Key != string(assistantwire.TodoLineKeyFinishedSeen) {
			t.Fatalf("seen long ago = %s/%+v, want todo/finished_seen", row.board, row.view)
		}
	})

	t.Run("a later reopen voids the old judgment", func(t *testing.T) {
		f := settled("todo_reopened", idleRecord())
		reopened := finishedAt.Add(time.Minute)
		f.ReopenedAt = &reopened
		row := readRows([]Facts{f}, now)[0]
		if row.board == "pending_review" || row.view.Reason == assistantwire.TodoReasonFinishedUnseen {
			t.Fatalf("reopened row = %s/%+v, old finish evidence must not count", row.board, row.view)
		}
	})

	t.Run("another round after the judgment is live: not finished", func(t *testing.T) {
		f := settled("todo_live", idleRecord())
		f.Sessions[0].State = proto.StateWorking
		f.Sessions[0].Status = proto.StatusWorking
		row := readRows([]Facts{f}, now)[0]
		if row.board == "pending_review" {
			t.Fatalf("live run = %s/%+v, must not read as finished", row.board, row.view)
		}
	})

	for _, tc := range []struct {
		name string
		edit func(*Facts)
	}{
		{"judgment not done", func(f *Facts) { f.Check.Verdict = "not_done" }},
		{"no judgment or report", func(f *Facts) { f.Check = nil }},
		{"supervisor still reviewing", func(f *Facts) { f.Supervision.State = reviewPending }},
		{"owner verification", func(f *Facts) { f.Supervision.State = reviewUserCheck }},
		{"escalated to owner", func(f *Facts) { f.Supervision.State = reviewNeedsUser }},
		{"parked", func(f *Facts) { f.Supervision.State = reviewParked }},
		{"active blocker", func(f *Facts) {
			f.ActiveBlockers = []assistantwire.TodoActiveBlocker{{ID: "edge", TargetRef: "Approval", State: assistantwire.TodoBlockerStateActive}}
		}},
		{"runtime wait", func(f *Facts) {
			f.Phase = assistantwire.TaskPhaseWaiting
			f.WaitState = &assistantwire.TaskWaitState{WaitingOn: assistantwire.WaitDependency}
		}},
		{"start queued again", func(f *Facts) { f.StartQueuedAt = stoppedAt }},
		{"not supervised", func(f *Facts) { f.Supervision.Supervisor = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := settled("todo_negative", idleRecord())
			tc.edit(&f)
			row := readRows([]Facts{f}, now)[0]
			if row.board == "pending_review" && row.view.Reason == assistantwire.TodoReasonFinishedUnseen {
				t.Fatalf("unexpected finished reading: %s/%+v", row.board, row.view)
			}
		})
	}
}
