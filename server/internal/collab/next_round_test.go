package collab

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/collabwire"
)

func adviseRun(t *testing.T, x *Executor, group collabwire.GroupID, run collabwire.GroupRunID) error {
	t.Helper()
	done := make(chan error, 1)
	x.Advise(group, run, "English", func(err error) { done <- err })
	return <-done
}

// newWaitingTable is a roundtable whose first round is over: it waits for the owner.
func newWaitingTable(t *testing.T, opts ...EngineOption) (*Engine, *fakeTransport, *Executor, collabwire.GroupRun) {
	t.Helper()
	eng := NewEngine(NewMemoryStore(), opts...)
	tr := newFakeTransport()
	tr.answers["ann"], tr.answers["bob"], tr.answers["host"] = "two weeks", "monthly", "One more round on the QA week; @bob first."
	x := startExecutor(t, eng, tr)
	run := startTable(t, eng, newRoundtableGroup(t, eng))
	x.Wait()
	run, err := eng.GetRun(t.Context(), run.ID)
	if err != nil || run.RoundtablePhase != collabwire.RoundtablePhaseFeedbackWindow {
		t.Fatalf("run = %+v, %v", run, err)
	}
	return eng, tr, x, run
}

func offer(t *testing.T, eng *Engine, id collabwire.GroupRunID) *collabwire.NextRoundOffer {
	t.Helper()
	run, err := eng.GetRun(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	o, err := eng.NextRoundOffer(t.Context(), run)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// The chair's suggestion is a message and nothing more: the names in it wake nobody, and the round starts only when the
// owner says so, in the owner's order.
func TestChairSuggestsAndTheOwnerOpensTheNextRound(t *testing.T) {
	ctx := t.Context()
	eng, tr, x, run := newWaitingTable(t)
	if err := adviseRun(t, x, run.GroupID, run.ID); err != nil {
		t.Fatal(err)
	}
	x.Wait()
	if got := tr.dispatched(); !slices.Equal(got, []collabwire.ParticipantID{"ann", "bob", "host"}) {
		t.Fatalf("the suggestion woke someone: %v", got)
	}
	if p := tr.prompts["host"]; !strings.Contains(p, "whether another round is worth it") || !strings.Contains(p, "Bob: monthly") {
		t.Fatalf("the chair's prompt:\n%s", p)
	}
	waiting, err := eng.GetRun(ctx, run.ID)
	if err != nil || !awaitsOwner(waiting) || waiting.CurrentRound != 1 || waiting.Resolution != nil {
		t.Fatalf("the suggestion moved the roundtable: %+v, %v", waiting, err)
	}
	msgs, err := eng.listAllMessages(ctx, run.GroupID)
	if err != nil {
		t.Fatal(err)
	}
	last := msgs[len(msgs)-1]
	if last.SenderID != "host" || last.Kind != collabwire.GroupMessageKindStatement || last.Text != tr.answers["host"] || last.RunID != run.ID {
		t.Fatalf("the suggestion was posted as %+v", last)
	}
	if o := offer(t, eng, run.ID); o == nil || !o.Available {
		t.Fatalf("offer = %+v", o)
	}
	for _, actor := range []collabwire.ParticipantID{"host", "ann", "stranger"} {
		if _, err := eng.NextRound(ctx, run.GroupID, run.ID, actor, nil); !errors.Is(err, ErrUnauthorizedSpeaker) {
			t.Fatalf("%s opened a round: %v", actor, err)
		}
	}
	next, err := eng.NextRound(ctx, run.GroupID, run.ID, "owner", []collabwire.ParticipantID{"bob", "ann"})
	if err != nil || next.CurrentRound != 2 {
		t.Fatalf("next = %+v, %v", next, err)
	}
	x.Wait()
	if got := tr.dispatched(); !slices.Equal(got, []collabwire.ParticipantID{"ann", "bob", "host", "bob", "ann"}) {
		t.Fatalf("round 2 went %v", got)
	}
	if err := summaryRun(t, x, run.GroupID, run.ID); err != nil {
		t.Fatal(err)
	}
}

// The limits of RFC section 2.2 hold for the owner too. A refusal leaves the roundtable waiting for its summary.
func TestNextRoundKeepsTheRoundLimits(t *testing.T) {
	ctx := t.Context()
	evidence := func(t *testing.T, eng *Engine, run collabwire.GroupRun) {
		t.Helper()
		msgs, err := eng.listRunMessagesLocked(ctx, run.GroupID, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := eng.AddAnnotation(ctx, collabwire.AddAnnotationRequest{GroupID: run.GroupID, MessageID: msgs[len(msgs)-1].ID,
			ActorID: "owner", Kind: collabwire.AnnotationKindEvidence, Text: "the QA log"}); err != nil {
			t.Fatal(err)
		}
	}
	refused := func(t *testing.T, eng *Engine, x *Executor, run collabwire.GroupRun, limit collabwire.RunStopReason) {
		t.Helper()
		before, _ := eng.GetRun(ctx, run.ID)
		if o := offer(t, eng, run.ID); o == nil || o.Available || o.Limit != limit {
			t.Fatalf("offer = %+v, want refused by %s", o, limit)
		}
		if _, err := eng.NextRound(ctx, run.GroupID, run.ID, "owner", nil); !errors.Is(err, ErrGuardrailTripped) || !strings.Contains(err.Error(), string(limit)) {
			t.Fatalf("next round = %v, want refused by %s", err, limit)
		}
		after, _ := eng.GetRun(ctx, run.ID)
		if !awaitsOwner(after) || after.CurrentRound != before.CurrentRound || after.ConsecutiveNoEvidenceRounds != before.ConsecutiveNoEvidenceRounds {
			t.Fatalf("a refused round changed the run: %+v", after)
		}
		if err := summaryRun(t, x, run.GroupID, run.ID); err != nil {
			t.Fatalf("no summary after the refusal: %v", err)
		}
	}
	next := func(t *testing.T, eng *Engine, x *Executor, run collabwire.GroupRun) collabwire.GroupRun {
		t.Helper()
		if _, err := eng.NextRound(ctx, run.GroupID, run.ID, "owner", nil); err != nil {
			t.Fatal(err)
		}
		x.Wait()
		run, err := eng.GetRun(ctx, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		return run
	}
	t.Run("three rounds", func(t *testing.T) {
		eng, _, x, run := newWaitingTable(t)
		for round := 1; round < collabwire.DefaultMaxRounds; round++ {
			evidence(t, eng, run)
			run = next(t, eng, x, run)
		}
		evidence(t, eng, run)
		refused(t, eng, x, run, collabwire.RunStopReasonMaxRoundsReached)
	})
	t.Run("two rounds without evidence", func(t *testing.T) {
		eng, _, x, run := newWaitingTable(t)
		run = next(t, eng, x, run)
		refused(t, eng, x, run, collabwire.RunStopReasonNoNewEvidence)
	})
	t.Run("evidence allows the third", func(t *testing.T) {
		eng, _, x, run := newWaitingTable(t)
		run = next(t, eng, x, run)
		evidence(t, eng, run)
		if run = next(t, eng, x, run); run.CurrentRound != 3 {
			t.Fatalf("round %d", run.CurrentRound)
		}
	})
}

func TestNextRoundRefusesOtherOrdersAndStates(t *testing.T) {
	ctx := t.Context()
	eng, tr, x, run := newWaitingTable(t)
	for _, order := range [][]collabwire.ParticipantID{{"host"}, {"owner"}, {"stranger"}, {"bob", "bob"}, {"bob", "stranger"}} {
		if _, err := eng.NextRound(ctx, run.GroupID, run.ID, "owner", order); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("order %v: %v", order, err)
		}
	}
	if _, err := eng.NextRound(ctx, "elsewhere", run.ID, "owner", nil); err == nil {
		t.Fatal("a round opened from another group")
	}
	if got := tr.dispatched(); len(got) != 2 {
		t.Fatalf("a refused order reached someone: %v", got)
	}
	if err := summaryRun(t, x, run.GroupID, run.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.NextRound(ctx, run.GroupID, run.ID, "owner", nil); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("a closed roundtable went on: %v", err)
	}
	if o := offer(t, eng, run.ID); o != nil {
		t.Fatalf("a closed roundtable offers %+v", o)
	}
}

// The event that ends a round names the statement that ended it, for a listener that hears it after the next round began.
func TestTheEndOfARoundNamesItsLastStatement(t *testing.T) {
	var ended []collabwire.GroupMessageID
	eng, _, x, run := newWaitingTable(t, WithEventListener(func(ev collabwire.CollabEvent) {
		if ev.Kind == collabwire.CollabEventKindPhaseChanged && ev.Detail == string(collabwire.RoundtablePhaseFeedbackWindow) {
			ended = append(ended, ev.MessageID)
		}
	}))
	if _, err := eng.NextRound(t.Context(), run.GroupID, run.ID, "owner", nil); err != nil {
		t.Fatal(err)
	}
	x.Wait()
	if len(ended) != 2 {
		t.Fatalf("rounds ended: %v", ended)
	}
	for i, id := range ended {
		if m, err := eng.Message(t.Context(), run.GroupID, id); err != nil || m.Round != i+1 || m.Kind != collabwire.GroupMessageKindStatement {
			t.Fatalf("round %d ended with %+v, %v", i+1, m, err)
		}
	}
}

// A suggestion that never comes leaves the owner where they were, and says so unless they declined it themselves.
func TestFailedSuggestionLeavesTheRoundtableWaiting(t *testing.T) {
	for reason, failure := range map[collabwire.RunStopReason]error{
		collabwire.RunStopReasonDispatchDenied:   ErrDispatchDenied,
		collabwire.RunStopReasonDispatchFailed:   errors.New("offline"),
		collabwire.RunStopReasonTimeoutGuardrail: context.DeadlineExceeded,
	} {
		t.Run(string(reason), func(t *testing.T) {
			eng, _, x, run := newWaitingTable(t)
			before, _ := eng.listAllMessages(t.Context(), run.GroupID)
			x.transport = failedDispatch{failure}
			var told collabwire.CollabEvent
			waits := false // whether a client that reads the run on the last event finds the decision back with the owner
			eng.SubscribeEvents(func(ev collabwire.CollabEvent) {
				now, err := eng.GetRun(context.WithoutCancel(t.Context()), run.ID)
				told, waits = ev, err == nil && awaitsOwner(now)
			})
			if err := adviseRun(t, x, run.GroupID, run.ID); err == nil {
				t.Fatal("the failure was not reported")
			}
			after, err := eng.GetRun(t.Context(), run.ID)
			if err != nil || !awaitsOwner(after) {
				t.Fatalf("run = %+v, %v", after, err)
			}
			msgs, _ := eng.listAllMessages(t.Context(), run.GroupID)
			noted := len(msgs) == len(before)+1 && strings.Contains(msgs[len(msgs)-1].Text, string(reason))
			if noted == (reason == collabwire.RunStopReasonDispatchDenied) {
				t.Fatalf("messages after the failure: %+v", msgs[len(before):])
			}
			if !waits || told.GroupID != run.GroupID || told.RunID != run.ID {
				t.Fatalf("other clients were last told %+v, while the chair still held the turn", told)
			}
		})
	}
}

// Out of time or budget, the offer says so and a refused round leaves the run as it is.
func TestNextRoundWithoutTimeOrBudget(t *testing.T) {
	refused := func(t *testing.T, eng *Engine, run collabwire.GroupRun, limit collabwire.RunStopReason) {
		t.Helper()
		if o := offer(t, eng, run.ID); o == nil || o.Available || o.Limit != limit {
			t.Fatalf("offer = %+v, want refused by %s", o, limit)
		}
		if _, err := eng.NextRound(t.Context(), run.GroupID, run.ID, "owner", nil); !errors.Is(err, ErrGuardrailTripped) {
			t.Fatalf("err = %v", err)
		}
		if after, err := eng.GetRun(t.Context(), run.ID); err != nil || !awaitsOwner(after) {
			t.Fatalf("run = %+v, %v", after, err)
		}
	}
	// Only the members' time runs out: here the chair took six minutes over its suggestion.
	t.Run("time", func(t *testing.T) {
		eng, _, x, group := newApprovingTable(t, 0, 0)
		run := startTable(t, eng, group)
		x.Wait()
		x.transport.(*approvingTransport).memberTakes = 6 * time.Minute
		if err := adviseRun(t, x, group, run.ID); err != nil {
			t.Fatal(err)
		}
		refused(t, eng, run, collabwire.RunStopReasonTimeoutGuardrail)
	})
	t.Run("budget", func(t *testing.T) {
		eng, _, x, run := newWaitingTable(t, WithGroupBudget(collabwire.GroupBudget{MaxGroupHops: 3}))
		if err := adviseRun(t, x, run.GroupID, run.ID); err != nil {
			t.Fatal(err)
		}
		refused(t, eng, run, collabwire.RunStopReasonCausalBudgetExhausted)
	})
}

// Declining the chair's card gives back exactly the time it was open, not the whole wait it could have had.
func TestDecliningASuggestionDoesNotStretchTheRun(t *testing.T) {
	eng, tr, x, group := newApprovingTable(t, time.Minute, 0)
	run := startTable(t, eng, group)
	x.Wait()
	waiting, err := eng.GetRun(t.Context(), run.ID)
	if err != nil {
		t.Fatal(err)
	}
	tr.answer = ErrDispatchDenied
	for range 3 {
		if err := adviseRun(t, x, group, run.ID); !errors.Is(err, ErrDispatchDenied) {
			t.Fatal(err)
		}
	}
	after, err := eng.GetRun(t.Context(), run.ID)
	if got := after.DeadlineAt.Sub(waiting.DeadlineAt); err != nil || !awaitsOwner(after) || got != 3*time.Minute {
		t.Fatalf("three one-minute cards moved the deadline by %v; run %+v, %v", got, after, err)
	}
}

// The owner may think as long as they like between rounds: no choice they make afterwards finds the time gone, and the
// members have exactly the time they had left. The wait is counted across a restart.
func TestTheOwnersTimeBetweenRoundsIsNotCounted(t *testing.T) {
	for name, choose := range map[string]func(*testing.T, *Engine, *Executor, collabwire.GroupRun){
		"another round": func(t *testing.T, eng *Engine, x *Executor, run collabwire.GroupRun) {
			if _, err := eng.NextRound(t.Context(), run.GroupID, run.ID, "owner", nil); err != nil {
				t.Fatal(err)
			}
			x.Wait()
		},
		"suggestion": func(t *testing.T, _ *Engine, x *Executor, run collabwire.GroupRun) {
			if err := adviseRun(t, x, run.GroupID, run.ID); err != nil {
				t.Fatal(err)
			}
		},
		"summary": func(t *testing.T, _ *Engine, x *Executor, run collabwire.GroupRun) {
			if err := summaryRun(t, x, run.GroupID, run.ID); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			clock := &slowClock{now: time.Now().UTC()}
			cell := &kvCell{}
			open := func() (*Engine, *Executor) {
				store, err := NewKVStore(cell.load, cell.save)
				if err != nil {
					t.Fatal(err)
				}
				eng := NewEngine(store, WithClock(clock.Now))
				tr := newFakeTransport()
				tr.answers["ann"], tr.answers["bob"], tr.answers["host"] = "two weeks", "monthly", "Go on."
				return eng, startExecutor(t, eng, tr)
			}
			eng, x := open()
			run := startTable(t, eng, newRoundtableGroup(t, eng))
			x.Wait()
			waiting, err := eng.GetRun(t.Context(), run.ID)
			if err != nil {
				t.Fatal(err)
			}
			clock.pass(3 * time.Hour)
			x.Close()
			eng, x = open()
			if err := eng.InterruptDeliveries(t.Context()); err != nil {
				t.Fatal(err)
			}
			if o := offer(t, eng, run.ID); o == nil || !o.Available {
				t.Fatalf("offer after three hours = %+v", o)
			}
			now := clock.Now()
			choose(t, eng, x, waiting)
			after, err := eng.GetRun(t.Context(), run.ID)
			if err != nil || after.StopReason == collabwire.RunStopReasonTimeoutGuardrail {
				t.Fatalf("run = %+v, %v", after, err)
			}
			if left, had := after.DeadlineAt.Sub(now), waiting.DeadlineAt.Sub(waiting.UpdatedAt); left != had {
				t.Fatalf("the members have %v left, want the %v they had", left, had)
			}
		})
	}
}

// What the owner writes between and during rounds reaches the chair in its suggestion and in the later summary.
func TestTheChairHearsTheOwnerAcrossRounds(t *testing.T) {
	eng, tr, x, run := newWaitingTable(t)
	say := func(text string) {
		t.Helper()
		if _, err := eng.PostMessage(t.Context(), collabwire.PostMessageRequest{GroupID: run.GroupID, SenderID: "owner", Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	say("mind the QA week")
	if err := adviseRun(t, x, run.GroupID, run.ID); err != nil {
		t.Fatal(err)
	}
	if p := tr.prompts["host"]; !strings.Contains(p, "Owner: mind the QA week") {
		t.Fatalf("the suggestion was asked without the owner's words:\n%s", p)
	}
	if _, err := eng.NextRound(t.Context(), run.GroupID, run.ID, "owner", nil); err != nil {
		t.Fatal(err)
	}
	x.Wait()
	say("and the holidays")
	if err := summaryRun(t, x, run.GroupID, run.ID); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Owner: mind the QA week", "Host: One more round", "Owner: and the holidays"} {
		if !strings.Contains(tr.prompts["host"], want) {
			t.Errorf("the summary was asked without %q:\n%s", want, tr.prompts["host"])
		}
	}
}
