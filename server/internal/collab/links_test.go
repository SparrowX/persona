package collab

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/collabwire"
	"github.com/nwverse/persona/server/internal/wireids"
	"pgregory.net/rapid"
)

func TestLinkProposals(t *testing.T) {
	for name, c := range map[string]struct {
		text, summary string
		card          wireids.InteractionID
		todos         []wireids.TodoID
	}{
		"none":            {"Two weeks.", "Two weeks.", "", nil},
		"both":            {"Two weeks.\n\nLink todo: todo_1\nLink todo: todo_2\nLink card: ix_9\n", "Two weeks.", "ix_9", []wireids.TodoID{"todo_1", "todo_2"}},
		"repeated":        {"Two weeks.\nLink todo: todo_1\nLink todo: todo_1", "Two weeks.", "", []wireids.TodoID{"todo_1"}},
		"in the middle":   {"Link todo: todo_1\nis what Bob asked for.", "Link todo: todo_1\nis what Bob asked for.", "", nil},
		"a sentence":      {"Two weeks.\nLink todo: the release one", "Two weeks.\nLink todo: the release one", "", nil},
		"other label":     {"Two weeks.\nOpen: QA", "Two weeks.\nOpen: QA", "", nil},
		"only proposals":  {"Link todo: todo_1", "Link todo: todo_1", "", nil},
		"as people write": {"Two weeks.\n- **Link todo:** todo_1\n* Link todo\uff1a`todo_2`\nlink card: <ix_9>.", "Two weeks.", "ix_9", []wireids.TodoID{"todo_1", "todo_2"}},
		"second card":     {"Two weeks.\nLink card: ix_1\nLink card: ix_2", "Two weeks.\nLink card: ix_1", "ix_2", nil},
		"no id":           {"Two weeks.\nLink card:", "Two weeks.\nLink card:", "", nil},
	} {
		t.Run(name, func(t *testing.T) {
			summary, todos, card := linkProposals(c.text)
			if summary != c.summary || card != c.card || !slices.Equal(todos, c.todos) {
				t.Fatalf("got %q, %v, %q", summary, todos, card)
			}
		})
	}
	long := "Two weeks." + "\nLink todo: todo_a"
	for i := range 40 {
		long += "\nLink todo: todo_" + strings.Repeat("x", i+1)
	}
	if summary, todos, _ := linkProposals(long); len(todos) != collabwire.MaxProposedTodos || strings.Count(summary, "Link todo:") != 41-collabwire.MaxProposedTodos {
		t.Fatalf("%d proposals kept, summary %q", len(todos), summary)
	}
}

// Whatever the chair writes, its answer comes apart into its words and its proposals, and nothing gets lost: the summary
// is the start of the answer, and every line taken off is blank or proposes something that was kept.
func TestLinkProposalsKeepsEveryWord(t *testing.T) {
	line := rapid.OneOf(
		rapid.SampledFrom([]string{"", " ", "Two weeks.", "Link todo:", "Link card: two ids", "- **Link todo:** `todo_1`", "link CARD\uff1a<ix_1>.", "Link todo: todo_1\r", "\u00a0"}),
		rapid.StringMatching(`Link (todo|card): [a-c]{1,2}`),
		rapid.StringMatching(`Link (todo|card): [a-z]{198,202}`),
		rapid.String(),
	)
	rapid.Check(t, func(rt *rapid.T) {
		checkLinkProposals(rt, strings.Join(rapid.SliceOfN(line, 0, 40).Draw(rt, "lines"), "\n"))
	})
}

func checkLinkProposals(t rapid.TB, text string) {
	t.Helper()
	whole := strings.TrimSpace(text)
	summary, todos, card := linkProposals(text)
	rest, ok := strings.CutPrefix(whole, summary)
	if !ok || (summary == "") != (whole == "") {
		t.Fatalf("%q became %q", text, summary)
	}
	var wantTodos []wireids.TodoID
	var wantCard wireids.InteractionID
	for _, l := range strings.Split(rest, "\n") {
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		m := proposalLine.FindStringSubmatch(l)
		if m == nil {
			t.Fatalf("%q lost the line %q", text, l)
		}
		switch id := wireids.TodoID(m[2]); {
		case strings.EqualFold(m[1], "card"):
			if wantCard != "" && string(wantCard) != m[2] {
				t.Fatalf("%q lost a second card", text)
			}
			wantCard = wireids.InteractionID(m[2])
		case !slices.Contains(wantTodos, id):
			wantTodos = append(wantTodos, id)
		}
	}
	if card != wantCard || len(todos) != len(wantTodos) || len(todos) > collabwire.MaxProposedTodos {
		t.Fatalf("%q proposes %v and %q, want %v and %q", text, todos, card, wantTodos, wantCard)
	}
	for _, id := range todos {
		if !slices.Contains(wantTodos, id) || len(id) > collabwire.MaxCardRefRunes {
			t.Fatalf("%q proposes %q", text, id)
		}
	}
	if len(card) > collabwire.MaxCardRefRunes {
		t.Fatalf("%q proposes a card of %d characters", text, len(card))
	}
}

// Proposals written after a summary come back exactly.
func TestLinkProposalsReadsBackWhatWasWritten(t *testing.T) {
	id := rapid.StringMatching(`[A-Za-z0-9][A-Za-z0-9_-]{0,199}`)
	rapid.Check(t, func(rt *rapid.T) {
		summary := strings.TrimSpace(rapid.String().Draw(rt, "words") + ".")
		ids := rapid.SliceOfNDistinct(id, 0, collabwire.MaxProposedTodos, rapid.ID[string]).Draw(rt, "todos")
		card := wireids.InteractionID(rapid.OneOf(rapid.Just(""), id).Draw(rt, "card"))
		text, want := summary, []wireids.TodoID(nil)
		for _, x := range ids {
			text += "\nLink todo: " + x
			want = append(want, wireids.TodoID(x))
		}
		if card != "" {
			text += "\nLink card: " + string(card)
		}
		gotSummary, gotTodos, gotCard := linkProposals(text)
		if gotSummary != summary || !slices.Equal(gotTodos, want) || gotCard != card {
			rt.Fatalf("%q came back as %q, %v, %q", text, gotSummary, gotTodos, gotCard)
		}
	})
}

// The chair proposes and the owner links. Nothing links by itself, and links move neither the run nor anyone in it.
func TestOnlyTheOwnerLinksAResolution(t *testing.T) {
	ctx := t.Context()
	eng, tr, x, run := newWaitingTable(t)
	link := func(actor collabwire.ParticipantID, card wireids.InteractionID, todos ...wireids.TodoID) (collabwire.GroupRun, error) {
		return eng.LinkResolution(ctx, collabwire.LinkResolutionRequest{GroupID: run.GroupID, RunID: run.ID, ActorID: actor, TodoIDs: todos, DecisionCardRef: card})
	}
	if _, err := link("owner", "", "todo_1"); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("linked before there was a result: %v", err)
	}
	tr.answers["host"] = "Two weeks.\nLink todo: todo_1\nLink card: ix_9"
	if err := summaryRun(t, x, run.GroupID, run.ID); err != nil {
		t.Fatal(err)
	}
	closed, err := eng.GetRun(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	r := closed.Resolution
	if r == nil || r.Summary != "Two weeks." || !slices.Equal(r.ProposedTodoIds, []wireids.TodoID{"todo_1"}) || r.ProposedCardRef != "ix_9" ||
		len(r.LinkedTodoIds) != 0 || r.DecisionCardRef != "" || closed.Status != collabwire.GroupRunStatusConverged {
		t.Fatalf("the proposal did more than propose: %+v", closed)
	}
	msgs, _ := eng.listAllMessages(ctx, run.GroupID)
	if last := msgs[len(msgs)-1]; last.Text != "Two weeks." {
		t.Fatalf("the posted summary still has the proposals: %q", last.Text)
	}
	for _, actor := range []collabwire.ParticipantID{"host", "ann", "stranger"} {
		if _, err := link(actor, "ix_9", "todo_1"); !errors.Is(err, ErrUnauthorizedSpeaker) {
			t.Fatalf("%s linked: %v", actor, err)
		}
	}
	linked, err := link("owner", "ix_9", "todo_1", "todo_2", "todo_1")
	if err != nil || !slices.Equal(linked.Resolution.LinkedTodoIds, []wireids.TodoID{"todo_1", "todo_2"}) || linked.Resolution.DecisionCardRef != "ix_9" {
		t.Fatalf("linked = %+v, %v", linked.Resolution, err)
	}
	if linked.Status != closed.Status || linked.Epoch != closed.Epoch || linked.RoundtablePhase != closed.RoundtablePhase || linked.Resolution.Kind != collabwire.ResolutionKindRecommendation {
		t.Fatalf("linking moved the run: %+v", linked)
	}
	x.Wait()
	if got := tr.dispatched(); len(got) != 3 {
		t.Fatalf("linking woke someone: %v", got)
	}
	cleared, err := link("owner", "")
	if err != nil || len(cleared.Resolution.LinkedTodoIds) != 0 || cleared.Resolution.DecisionCardRef != "" {
		t.Fatalf("cleared = %+v, %v", cleared.Resolution, err)
	}
	if _, err := link("owner", "", ""); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("an empty id: %v", err)
	}
}
