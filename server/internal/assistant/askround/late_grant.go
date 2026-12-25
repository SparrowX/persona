package askround

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ownerwait"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// ExpiredCard is the card question to-do a came from, as the ledger kept it: expired, from the same asker, its questions
// a's own. The zero card, bound to no task, when nothing there proves it.
func ExpiredCard(ctx context.Context, recorder Recorder, a AskTodo) proto.Interaction {
	if recorder == nil {
		return proto.Interaction{}
	}
	rec, err := recorder.InteractionRecord(ctx, a.Interaction)
	if err != nil || rec == nil || rec.Status != "expired" || rec.Interaction.MachineID != string(a.MachineID) ||
		rec.Interaction.SessionID != string(a.SessionID) || len(rec.Interaction.Questions) != len(a.Questions) {
		return proto.Interaction{}
	}
	for i, q := range rec.Interaction.Questions {
		if strings.TrimSpace(q.Question) != a.Questions[i] {
			return proto.Interaction{}
		}
	}
	return rec.Interaction
}

// CardQuestions preserves the form on new records and recovers older ones from their own expired card.
// Missing history leaves a free-text question, never options guessed from localized notes.
func CardQuestions(ctx context.Context, recorder Recorder, a AskTodo) []proto.Question {
	if len(a.QuestionDetails) > 0 {
		return a.QuestionDetails
	}
	if card := ExpiredCard(ctx, recorder, a); len(card.Questions) > 0 {
		return card.Questions
	}
	var questions []proto.Question
	for _, q := range a.Questions {
		questions = append(questions, proto.Question{Question: q})
	}
	return questions
}

// LateGrant is the owner's answer to expired card as the live card would have resolved with it, when it chooses an option
// that grants execution to the task the card was bound to; ok false otherwise. linkedAt is when the task's Agent took it,
// reopenedAt when the task was last reopened (nil: never), changedAt every other time its read-only work changed: a card
// raised before any of them asked about other work, and grants nothing to this.
func LateGrant(card proto.Interaction, choices []prompts.AskTodoChoice, linkedAt time.Time, reopenedAt *time.Time, changedAt ...time.Time) (proto.Resolution, bool) {
	if reopenedAt != nil {
		changedAt = append(changedAt, *reopenedAt)
	}
	stale := slices.ContainsFunc(append(changedAt, linkedAt), func(at time.Time) bool { return !card.CreatedAt.After(at) })
	if card.Kind != proto.IxQuestion || card.TodoID == "" || linkedAt.IsZero() || stale {
		return proto.Resolution{}, false
	}
	answers, grants := map[string]string{}, false
	for _, c := range choices {
		answers[c.Question] = c.Choice
		_, granted := ownerwait.GrantOption(card, c.Question, c.Choice)
		grants = grants || granted
	}
	return proto.Resolution{Answers: answers}, grants
}
