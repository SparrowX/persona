package askround_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// savedAsks is a host whose settings hold the questions an earlier server saved.
type savedAsks struct {
	askround.Host
	saved savedSettings
}

type savedSettings struct {
	platform.Store
	raw []byte
}

func (h savedAsks) Store() platform.Store { return h.saved }

func (s savedSettings) Setting(_ context.Context, _ string, out any) (bool, error) {
	return true, json.Unmarshal(s.raw, out)
}

// A question an earlier server saved with a default loses it once loaded when an option it recommends grants execution,
// also one whose default was being sent; its deadline stays. Every other question is loaded as it was saved.
func TestSavedGrantQuestionHasNoDefault(t *testing.T) {
	at := time.Date(2026, 11, 10, 9, 30, 0, 0, time.UTC)
	rapid.Check(t, func(r *rapid.T) {
		a := askround.AskTodo{TodoID: "ask_1", Deadline: at, Reversible: rapid.Bool().Draw(r, "reversible"), ByDefault: rapid.Bool().Draw(r, "being sent")}
		grants := false
		for i := range rapid.IntRange(1, 3).Draw(r, "questions") {
			var q proto.Question
			for j := range rapid.IntRange(1, 3).Draw(r, "options") {
				q.Options = append(q.Options, proto.QuestionOption{Label: fmt.Sprintf("%d-%d", i, j), GrantsExecute: rapid.Bool().Draw(r, "grants")})
			}
			pick := rapid.SampledFrom(q.Options).Draw(r, "recommended")
			a.QuestionDetails, a.Recommends = append(a.QuestionDetails, q), append(a.Recommends, pick.Label)
			grants = grants || pick.GrantsExecute
		}
		raw, err := json.Marshal([]askround.AskTodo{a})
		if err != nil {
			r.Fatal(err)
		}
		var b askround.AskTodoBook
		if !askround.LoadAskTodos(context.Background(), savedAsks{saved: savedSettings{raw: raw}}, &b) || len(b.List()) != 1 {
			r.Fatal("the saved question was not loaded")
		}
		got := b.List()[0]
		if got.Reversible != (a.Reversible && !grants) || got.ByDefault != (a.ByDefault && !grants) || !got.Deadline.Equal(at) {
			r.Fatalf("loaded %+v from %+v, recommended grant %v", got, a, grants)
		}
		if _, ends := askround.ExpiredQuestionDeadline(got); grants && ends != askround.DefaultNever {
			r.Fatalf("shown as %q at its deadline", ends)
		}
	})
}

// A deadline on a card that grants execution says the owner has to press it, not that it cannot be undone.
func TestCardDeadlineTextOfAGrant(t *testing.T) {
	at := time.Date(2026, 11, 10, 9, 30, 0, 0, time.UTC)
	for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		before, past := askround.CardDeadlineText(l, time.UTC, at, false, true, at.Add(-time.Hour)), askround.CardDeadlineText(l, time.UTC, at, true, true, at)
		if before == past || before == askround.DeadlineText(l, time.UTC, at, false, at.Add(-time.Hour)) || past == askround.DeadlineText(l, time.UTC, at, false, at) {
			t.Errorf("%v: before %q, past %q", l, before, past)
		}
		if got := askround.CardDeadlineText(l, time.UTC, at, true, false, at.Add(-time.Hour)); got != askround.DeadlineText(l, time.UTC, at, true, at.Add(-time.Hour)) {
			t.Errorf("%v: another card's line changed: %q", l, got)
		}
	}
	if got := askround.CardDeadlineText(i18n.En, time.UTC, time.Time{}, false, true, at); got != "" {
		t.Errorf("a card without a deadline says %q", got)
	}
}

// The note on a recommended option that grants execution says the owner has to choose it, beside one that cannot be undone.
func TestRecommendedGrantNote(t *testing.T) {
	at := time.Date(2026, 11, 10, 9, 30, 0, 0, time.UTC)
	qs := []proto.Question{{Question: "A", Options: []proto.QuestionOption{{Label: "Allow", GrantsExecute: true}}}, {Question: "B", Options: []proto.QuestionOption{{Label: "Delete"}}}}
	askround.MarkRecommended(i18n.En, time.UTC, qs, askround.Deadline{At: at, Recommends: []string{"Allow", "Delete"}})
	if got := qs[0].Options[0].Description; got != "Recommended · deadline 11-10 09:30 (only you can allow this, never taken automatically)" {
		t.Errorf("grant: %q", got)
	}
	if got := qs[1].Options[0].Description; got != "Recommended · deadline 11-10 09:30 (cannot be undone, never taken automatically)" {
		t.Errorf("another option: %q", got)
	}
}

// GrantCard sees a grant only in an option its own question recommends.
func TestGrantCard(t *testing.T) {
	grant, read := proto.QuestionOption{Label: "Allow", GrantsExecute: true}, proto.QuestionOption{Label: "Keep reading"}
	for recommend, want := range map[string]bool{"Allow": true, " Allow ": true, "Keep reading": false, "": false} {
		ix := proto.Interaction{Questions: []proto.Question{{Question: "A", Options: []proto.QuestionOption{read}, Recommend: "Keep reading"},
			{Question: "B", Options: []proto.QuestionOption{grant, read}, Recommend: recommend}}}
		if got := askround.GrantCard(ix); got != want {
			t.Errorf("recommend %q: %v, want %v", recommend, got, want)
		}
	}
}
