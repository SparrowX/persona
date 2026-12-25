package projection

import (
	"testing"
	"time"

	todoview "github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// The Canonical placement fixes the Core Task phase/idle reason clients classify from, so the Codex/AGY reports
// (settled supervised work) and the Mac screen-dialog/first-message waits project through to the flat contract.
func TestSettledFinishProjectsToCoreIdleFinished(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	stoppedAt := now.Add(-time.Hour)
	finishedAt := now.Add(-30 * time.Minute)

	build := func(mutate func(*todoview.Facts)) todoview.Facts {
		f := todoview.Facts{
			ID: "todo_done", Title: "Finished work", CreatedAt: stoppedAt.Add(-time.Hour), UpdatedAt: finishedAt,
			Canonical: &assistantwire.TodoDisplayState{Section: "todo", Lifecycle: "open", ExecutionState: "idle"},
			Agents:    []todoview.Agent{{MachineID: "box", SessionID: "run-1", Title: "Run run-1", LinkedAt: &stoppedAt}},
			Sessions: []proto.Session{{
				MachineID: "box", SessionID: "run-1", Title: "Run run-1",
				Status: proto.StatusDone, State: proto.StateUnread, StateSince: stoppedAt, UpdatedAt: stoppedAt,
			}},
			Supervision: &todoview.Supervision{Supervisor: "conv_main"},
		}
		mutate(&f)
		return f
	}

	t.Run("judge waiting: idle finished, not stopped or not started", func(t *testing.T) {
		f := build(func(f *todoview.Facts) {
			f.Check = &assistantwire.TaskCheck{Verdict: "waiting", Reason: "model unavailable", At: finishedAt}
		})
		view := todoview.View(f, now)
		if view.Phase != assistantwire.TodoPhaseReady || view.Reason != assistantwire.TodoReasonFinishedUnseen {
			t.Fatalf("view = %s/%+v, want ready/finished_unseen", view.Phase, view)
		}
		summary := Summary("assistant", &f, view, nil, false)
		if summary.Phase != assistantwire.CoreTaskPhaseIdle || summary.Idle == nil {
			t.Fatalf("summary phase %s idle %+v, want idle", summary.Phase, summary.Idle)
		}
		if summary.Idle.Reason != assistantwire.CoreTaskIdleReasonFinished || !summary.Idle.Since.Equal(finishedAt) {
			t.Fatalf("idle = %+v, want finished at %v", summary.Idle, finishedAt)
		}
	})

	t.Run("agent reported done itself", func(t *testing.T) {
		reportedAt := finishedAt.Add(2 * time.Minute)
		f := build(func(f *todoview.Facts) {
			f.Supervision.Progress = &todoview.Progress{Kind: "done", At: reportedAt}
		})
		view := todoview.View(f, now)
		if view.Phase != assistantwire.TodoPhaseReady || !view.Since.Equal(reportedAt) {
			t.Fatalf("view = %s/%+v, want ready since %v", view.Phase, view, reportedAt)
		}
		summary := Summary("assistant", &f, view, nil, false)
		if summary.Phase != assistantwire.CoreTaskPhaseIdle ||
			summary.Idle.Reason != assistantwire.CoreTaskIdleReasonFinished ||
			!summary.Idle.Since.Equal(reportedAt) {
			t.Fatalf("idle = %+v, want finished at %v", summary.Idle, reportedAt)
		}
	})
}

func TestScreenDialogAndFirstMessageProjectToCoreNeedsYou(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	since := now.Add(-10 * time.Minute)

	dialog := todoview.Facts{
		ID: "todo_dialog", Title: "Trust dialog", CreatedAt: since, UpdatedAt: since,
		Canonical: &assistantwire.TodoDisplayState{Section: "working", Lifecycle: "open", ExecutionState: "running"},
		Agents:    []todoview.Agent{{MachineID: "box", SessionID: "run-1", Title: "Run run-1", LinkedAt: &since}},
		Sessions: []proto.Session{{
			MachineID: "box", SessionID: "run-1", Title: "Run run-1",
			Status: proto.StatusWorking, State: proto.StateNeedsYou, StateSince: since, UpdatedAt: since,
			AttentionReason: "终端对话框等你处理",
		}},
	}
	view := todoview.View(dialog, now)
	if view.Phase != assistantwire.TodoPhaseNeedsYou || view.Reason != assistantwire.TodoReasonAgentAsks || len(view.Asks) != 1 {
		t.Fatalf("dialog view = %s/%+v", view.Phase, view)
	}
	summary := Summary("assistant", &dialog, view, nil, false)
	if summary.Phase != assistantwire.CoreTaskPhaseNeedsYou || summary.Needs == nil ||
		summary.Needs.Kind != assistantwire.CoreTaskNeedsKindQuestion {
		t.Fatalf("dialog summary = %s needs %+v, want needs_you/question", summary.Phase, summary.Needs)
	}

	firstMessage := dialog
	firstMessage.ID = "todo_first"
	firstMessage.Canonical = &assistantwire.TodoDisplayState{Section: "todo", Lifecycle: "open", ExecutionState: "idle"}
	firstMessage.Sessions = []proto.Session{{
		MachineID: "box", SessionID: "run-1", Title: "Run run-1",
		Status: proto.StatusIdle, State: proto.StateIdle, StateSince: since, UpdatedAt: since,
		AwaitingFirstMessage: true,
	}}
	view = todoview.View(firstMessage, now)
	if view.Phase != assistantwire.TodoPhaseNeedsYou || view.Reason != assistantwire.TodoReasonAgentAsks {
		t.Fatalf("first-message view = %s/%+v, want needs_you/agent_asks", view.Phase, view)
	}
	summary = Summary("assistant", &firstMessage, view, nil, false)
	if summary.Phase != assistantwire.CoreTaskPhaseNeedsYou || summary.Needs == nil {
		t.Fatalf("first-message summary = %s needs %+v", summary.Phase, summary.Needs)
	}
}

// A supervised fresh start failure keeps the Core idle/start_failed wording (the old probe's phase/idle reason), so the
// tray does not call the task "not started" or "starting".
func TestStartFailedProjectsToCoreIdleStartFailed(t *testing.T) {
	for _, startError := range []string{
		"Trusting the directory",
		"agent_start_stalled: Codex did not reach its input box",
	} {
		t.Run(startError, func(t *testing.T) {
			now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
			failedAt := now.Add(-5 * time.Minute)
			f := todoview.Facts{
				ID: "todo_start", Title: "Trusting the directory", CreatedAt: failedAt, UpdatedAt: failedAt,
				Canonical:   &assistantwire.TodoDisplayState{Section: "needs_you", Lifecycle: "open", ExecutionState: "start_failed"},
				StartError:  startError,
				Supervision: &todoview.Supervision{Supervisor: "conv_main"},
			}
			view := todoview.View(f, now)
			if view.Phase != assistantwire.TodoPhaseWorking || view.Reason != assistantwire.TodoReasonPersonaWorking {
				t.Fatalf("supervised fresh failure view = %s/%+v, want working/persona_working", view.Phase, view)
			}
			summary := Summary("assistant", &f, view, nil, false)
			if summary.Phase != assistantwire.CoreTaskPhaseIdle || summary.Idle == nil ||
				summary.Idle.Reason != assistantwire.CoreTaskIdleReasonStartFailed || !summary.Idle.Since.Equal(failedAt) {
				t.Fatalf("summary = %s idle %+v, want idle/start_failed since %v", summary.Phase, summary.Idle, failedAt)
			}
		})
	}
}
