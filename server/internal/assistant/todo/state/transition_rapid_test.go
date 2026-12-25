package state_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/todo/state"
	"github.com/nwverse/persona/server/internal/domainkit/domaintest"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"pgregory.net/rapid"
)

// The put-off gate invariant (#39660): queued -> idle is the only way a queued start is cancelled, and it is
// allowed for every lifecycle and every epoch pair while leaving both epochs untouched. Every other transition
// between the queued and idle states keeps the execution table's old boundaries: idle -> idle is a no-op and
// no lifecycle terminal transition leaves a queued execution behind.
func TestRapidPutOffCancelsQueuedStart(t *testing.T) {
	lifecycles := []state.TodoLifecycle{
		state.TodoLifecycleOpen(), state.TodoLifecycleSomeday(), state.TodoLifecycleDelivered(),
		state.TodoLifecycleClosed(state.CloseReasonUserDone()), state.TodoLifecycleCancelled(),
	}
	ask := domaintest.Ok(t, state.ParseAskID("ask-1"))
	executions := []struct {
		name  string
		value state.ExecutionState
		ask   opt.Option[state.AskID]
	}{
		{"idle", state.ExecutionStateIdle(), opt.None[state.AskID]()},
		{"queued", state.ExecutionStateQueued(), opt.None[state.AskID]()},
		{"running", state.ExecutionStateRunning(), opt.None[state.AskID]()},
		{"needs_review", state.ExecutionStateNeedsReview(), opt.None[state.AskID]()},
		{"start_failed", state.ExecutionStateStartFailed(), opt.None[state.AskID]()},
		{"waiting_owner", ownerInput(t, ask, state.CanWaitYes()), opt.Some(ask)},
		{"waiting_agent_input", agentInput(t, ask, state.WaitActorOwner()), opt.Some(ask)},
		{"waiting_external", externalWait(t), opt.None[state.AskID]()},
	}
	rapid.Check(t, func(t *rapid.T) {
		from := rapid.SampledFrom(executions).Draw(t, "from")
		to := rapid.SampledFrom(executions).Draw(t, "to")
		lifecycle := rapid.SampledFrom(lifecycles).Draw(t, "lifecycle")
		reopen := rapid.Int64Range(0, 9).Draw(t, "reopen")
		run := rapid.Int64Range(0, 9).Draw(t, "run")
		repo := rapid.Int64Range(0, 9).Draw(t, "repo")
		before := snap(t, lifecycle, from.value, reopen, run, repo)

		got, f := outcome.Unpack(state.TransitionExecution(before, before, to.value, from.ask))
		isQueuedToIdle := from.name == "queued" && to.name == "idle"
		if isQueuedToIdle {
			want := snap(t, lifecycle, state.ExecutionStateIdle(), reopen, run, repo)
			if f != nil || got != want {
				t.Fatalf("queued->idle = %v, failure %s; want %v", got, domaintest.Describe(f), want)
			}
			return
		}
		if f != nil {
			if domaintest.Describe(f) != "refused state.execution.illegal" {
				t.Fatalf("unexpected failure %s for %s->%s", domaintest.Describe(f), from.name, to.name)
			}
			return
		}
		runEpoch := run
		if from.name != to.name && (to.name == "queued" || to.name == "running" && (from.name == "idle" || from.name == "start_failed") || to.name == "start_failed" && from.name == "idle") {
			runEpoch++
		}
		want := snap(t, lifecycle, to.value, reopen, runEpoch, repo)
		if got != want {
			t.Fatalf("%s->%s produced %v, want %v", from.name, to.name, got, want)
		}
	})
}

// snap restores a snapshot for the rapid generator, which has no *testing.T helper of its own.
func snap(t *rapid.T, lifecycle state.TodoLifecycle, execution state.ExecutionState, reopen, run, repo int64) state.Snapshot {
	t.Helper()
	epochs, f := outcome.Unpack(state.ParseEpochs(reopen, run, repo))
	if f != nil {
		t.Fatalf("parse epochs: %s", domaintest.Describe(f))
	}
	s, f := outcome.Unpack(state.RestoreSnapshot(lifecycle, execution, epochs))
	if f != nil {
		t.Fatalf("restore snapshot: %s", domaintest.Describe(f))
	}
	return s
}

// Cancelling a queued start never advances the run epoch: a later start attempt keeps its identity until a new
// queue or launch moves it.
func TestQueuedToIdleKeepsRunEpoch(t *testing.T) {
	before := snapshot(t, state.TodoLifecycleSomeday(), state.ExecutionStateQueued(), 2, 5, 7)
	got, f := outcome.Unpack(state.TransitionExecution(before, before, state.ExecutionStateIdle(), opt.None[state.AskID]()))
	want := snapshot(t, state.TodoLifecycleSomeday(), state.ExecutionStateIdle(), 2, 5, 7)
	if f != nil || got != want {
		t.Fatalf("someday/queued->idle = %v, failure %s; want %v", got, domaintest.Describe(f), want)
	}
}
