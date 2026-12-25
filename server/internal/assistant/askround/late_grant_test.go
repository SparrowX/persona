package askround_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// A late answer grants exactly when it chooses, by its exact label, an option the card marked as granting, the card was
// bound to a task, and it was raised after the task got its Agent, was last reopened and last changed. Its answers are the owner's own.
func TestLateGrant(t *testing.T) {
	asked := time.Date(2026, 11, 10, 9, 30, 0, 0, time.UTC)
	rapid.Check(t, func(r *rapid.T) {
		card := proto.Interaction{ID: "ix_1", Kind: proto.IxQuestion, CreatedAt: asked}
		if rapid.Bool().Draw(r, "bound") {
			card.TodoID = wireids.TodoID("todo_1")
		}
		var choices []prompts.AskTodoChoice
		chosen := false
		for i := range rapid.IntRange(1, 3).Draw(r, "questions") {
			q := proto.Question{Question: fmt.Sprintf("Q%d?", i)}
			for j := range rapid.IntRange(1, 3).Draw(r, "options") {
				q.Options = append(q.Options, proto.QuestionOption{Label: fmt.Sprintf("%d-%d", i, j), GrantsExecute: rapid.Bool().Draw(r, "grants")})
			}
			card.Questions = append(card.Questions, q)
			pick := rapid.SampledFrom(q.Options).Draw(r, "picked")
			words := pick.Label
			if rapid.Bool().Draw(r, "in words of their own") {
				words = "I would say " + pick.Label
			} else {
				chosen = chosen || pick.GrantsExecute
			}
			choices = append(choices, prompts.AskTodoChoice{Question: q.Question, Choice: words})
		}
		since := rapid.SampledFrom([]time.Time{{}, asked.Add(-time.Hour), asked, asked.Add(time.Hour)}).Draw(r, "linked")
		var reopened *time.Time
		if at := rapid.SampledFrom([]time.Time{{}, asked.Add(-time.Hour), asked, asked.Add(time.Hour)}).Draw(r, "reopened"); !at.IsZero() {
			reopened = &at
		}
		changed := rapid.SliceOfN(rapid.SampledFrom([]time.Time{{}, asked.Add(-time.Hour), asked, asked.Add(time.Hour)}), 0, 2).Draw(r, "changed")
		late := slices.ContainsFunc(changed, func(at time.Time) bool { return !at.Before(asked) })
		got, ok := askround.LateGrant(card, choices, since, reopened, changed...)
		if want := chosen && card.TodoID != "" && since.Equal(asked.Add(-time.Hour)) && (reopened == nil || reopened.Before(asked)) && !late; ok != want {
			r.Fatalf("grants %v, want %v", ok, want)
		}
		if ok && (len(got.Answers) != len(choices) || got.Answers[choices[0].Question] != choices[0].Choice || got.Dismiss || got.Late || got.AnsweredBy != "") {
			r.Fatalf("resolution %+v for %+v", got, choices)
		}
	})
	if _, ok := askround.LateGrant(proto.Interaction{}, nil, asked, nil); ok {
		t.Fatal("granted without a card")
	}
}
