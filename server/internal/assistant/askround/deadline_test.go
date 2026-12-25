package askround_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestParseDeadline(t *testing.T) {
	now := time.Date(2026, 11, 10, 8, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		in   string
		want time.Time
		err  bool
	}{
		{"", time.Time{}, false},
		{"90m", now.Add(90 * time.Minute), false},
		{"2026-11-10T18:00:00+08:00", time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC), false},
		{"2026-11-10T07:00:00Z", time.Time{}, true},
		{"800h", time.Time{}, true},
		{"tomorrow", time.Time{}, true},
	} {
		got, err := askround.ParseDeadline(tc.in, now)
		if (err != nil) != tc.err || !got.Equal(tc.want) {
			t.Errorf("ParseDeadline(%q) = %v, %v", tc.in, got, err)
		}
	}
}

func TestReadDeadlineArguments(t *testing.T) {
	now := time.Date(2026, 11, 10, 8, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ args, want string }{
		{`{"deadline":"1h","questions":[{"question":"Q","recommend":"A","options":[{"label":"A"},{"label":"B"}]}]}`, "reversible"},
		{`{"deadline":"1h","reversible":true,"questions":[{"question":"Q","options":[{"label":"A"},{"label":"B"}]}]}`, "recommend"},
		{`{"deadline":"1h","reversible":true,"questions":[{"question":"Q","recommend":"C","options":[{"label":"A"},{"label":"B"}]}]}`, "recommend"},
	} {
		var a askround.DeadlineArgs
		if err := json.Unmarshal([]byte(tc.args), &a); err != nil {
			t.Fatal(err)
		}
		if _, err := askround.ReadDeadline(a, now); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %v, want one about %q", tc.args, err, tc.want)
		}
	}
}

// A card whose recommended option grants execution is never answered by default, as an earlier server saved it too.
func TestDeadlineOfAGrantOnlyReminds(t *testing.T) {
	card := func(recommend string) proto.Interaction {
		return proto.Interaction{ToolName: "ask_user", ToolInput: json.RawMessage(`{"deadline":"2026-11-10T09:30:00Z","reversible":true,` +
			`"questions":[{"question":"Q","recommend":"` + recommend + `","options":[{"label":"Let it run","grants_execute":true},{"label":"Keep reading"}]}]}`)}
	}
	for recommend, reversible := range map[string]bool{"Let it run": false, "Keep reading": true} {
		if d, ok := askround.DeadlineOf(card(recommend)); !ok || d.At.IsZero() || d.Reversible != reversible {
			t.Errorf("recommend %q: deadline %+v %v, want reversible %v", recommend, d, ok, reversible)
		}
	}
}

func TestMarkRecommended(t *testing.T) {
	qs := []proto.Question{{Question: "Q", Options: []proto.QuestionOption{{Label: "A"}, {Label: "B", Description: "slower"}}}}
	at := time.Date(2026, 11, 10, 9, 30, 0, 0, time.UTC)
	askround.MarkRecommended(i18n.En, time.UTC, qs, askround.Deadline{At: at, Reversible: true, Recommends: []string{"B"}})
	if qs[0].Options[0].Description != "" || qs[0].Options[1].Label != "B" ||
		qs[0].Options[1].Description != "Recommended · taken if there is no answer by 11-10 09:30\nslower" {
		t.Fatalf("options %+v", qs[0].Options)
	}
}

// A recommend is kept when it names one of the question's options, with or without a deadline; reversible as the
// asker said it.
func TestRecommendAndKeepDecision(t *testing.T) {
	opts := []proto.QuestionOption{{Label: "A"}, {Label: "B"}}
	var a askround.DeadlineArgs
	_ = json.Unmarshal([]byte(`{"reversible":false,"questions":[{"recommend":" B "},{"recommend":"C"},{}]}`), &a)
	if got := []string{askround.Recommend(a, 0, opts), askround.Recommend(a, 1, opts), askround.Recommend(a, 2, opts), askround.Recommend(a, 3, opts)}; strings.Join(got, ",") != "B,,," {
		t.Fatalf("recommends %q", got)
	}
	var ix proto.Interaction
	askround.KeepDecision(&ix, a, askround.Deadline{})
	if ix.Deadline != nil || ix.Reversible == nil || *ix.Reversible {
		t.Fatalf("no deadline, reversible false: %+v %+v", ix.Deadline, ix.Reversible)
	}
	ix = proto.Interaction{}
	askround.KeepDecision(&ix, askround.DeadlineArgs{}, askround.Deadline{})
	if ix.Deadline != nil || ix.Reversible != nil {
		t.Fatalf("nothing said: %+v %+v", ix.Deadline, ix.Reversible)
	}
}

func TestExpiredQuestionDeadline(t *testing.T) {
	d := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name        string
		rec         askround.AskTodo
		wantDefault string
		wantZero    bool
	}{
		{"no deadline", askround.AskTodo{}, "", true},
		{"reversible recommended", askround.AskTodo{Deadline: d, Reversible: true, Recommends: []string{"A"}}, askround.DefaultTaken, false},
		{"irreversible", askround.AskTodo{Deadline: d, Reversible: false, Recommends: []string{"A"}}, askround.DefaultNever, false},
		{"default already handled", askround.AskTodo{Deadline: d, Reversible: true, Recommends: []string{"A"}, DueAt: d}, askround.DefaultNever, false},
		{"reversible without recommendation", askround.AskTodo{Deadline: d, Reversible: true}, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotAt, gotDefault := askround.ExpiredQuestionDeadline(tc.rec)
			if tc.wantZero {
				if !gotAt.IsZero() || gotDefault != "" {
					t.Fatalf("got %s/%q, want no deadline", gotAt, gotDefault)
				}
				return
			}
			if !gotAt.Equal(d) || gotDefault != tc.wantDefault {
				t.Fatalf("got %s/%q, want %s/%q", gotAt, gotDefault, d, tc.wantDefault)
			}
		})
	}
}

func TestDecisionDeadline(t *testing.T) {
	at := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	before, after := at.Add(-time.Hour), at.Add(time.Hour)
	for _, tc := range []struct {
		name                      string
		deadline, due             time.Time
		takes, ownerOnly, blocked bool
		want                      time.Time
		wantDefault               string
	}{
		{name: "none"},
		{name: "none, owner only", ownerOnly: true, wantDefault: askround.DefaultNever},
		{name: "taken at the deadline", deadline: at, takes: true, ownerOnly: true, want: at, wantDefault: askround.DefaultTaken},
		{name: "cannot be taken", deadline: at, want: at, wantDefault: askround.DefaultNever},
		{name: "default failed at the deadline", deadline: at, due: at, takes: true, want: at, wantDefault: askround.DefaultNever},
		{name: "reminded after it", deadline: at, due: after, want: at, wantDefault: askround.DefaultNever},
		{name: "handled before it", deadline: at, due: before, takes: true, wantDefault: askround.DefaultNever},
		{name: "answer blocked", deadline: at, takes: true, blocked: true, wantDefault: askround.DefaultNever},
	} {
		if got, def := askround.DecisionDeadline(tc.deadline, tc.due, tc.takes, tc.ownerOnly, tc.blocked); !got.Equal(tc.want) || def != tc.wantDefault {
			t.Errorf("%s: %v %q, want %v %q", tc.name, got, def, tc.want, tc.wantDefault)
		}
	}
}
