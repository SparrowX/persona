package orcahost

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// The options of a bot's question on its card, and what Orca gets of an answer (bots.go), for questions with any
// decisions and replies, answered as the clients answer them:
//   - an option is marked as the agents mark theirs, "(Recommended)", which every client shows as "Recommended", when the
//     bot recommends it and only then, and nothing says that the assistant recommends one (#41425);
//   - Orca gets its own labels, whichever were picked.
func TestRapidOrcaItemOptions(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		labels := rapid.Permutation([]string{"Front end", "end", "Not now", "Yes, today", "Keep it (Recommended)", "前端"}).Draw(t, "labels")
		it := proto.OrcaBotItem{ItemID: "i1", Title: "An item", Question: &proto.OrcaItemQuestion{EventID: "e1", Text: "Which first?"}}
		for i := range rapid.IntRange(1, 3).Draw(t, "decisions") {
			d := proto.OrcaItemDecision{Question: fmt.Sprintf("Question %d?", i+1), Multi: rapid.Bool().Draw(t, "several")}
			for _, label := range labels[:rapid.IntRange(1, len(labels)).Draw(t, "replies")] {
				d.Replies = append(d.Replies, proto.OrcaItemReply{Label: label, Recommended: rapid.Bool().Draw(t, "recommended")})
			}
			it.Question.Decisions = append(it.Question.Decisions, d)
		}
		ix := orcaItemInteraction("persona-1", it)
		res, want := proto.Resolution{Answers: map[string]string{}}, []string{}
		for i, d := range it.Question.Decisions {
			q := ix.Questions[i]
			if q.Recommend != "" || len(q.Options) != len(d.Replies) {
				t.Fatalf("question %+v for %+v", q, d)
			}
			var shown, own []string
			for j, r := range d.Replies {
				// The words a client shows of an option, and whether it tags it "Recommended" (web optionDisplay, iOS
				// QuestionOption.display).
				words, tagged := strings.CutSuffix(q.Options[j].Label, " (Recommended)")
				if tagged != (r.Recommended || strings.HasSuffix(r.Label, "(Recommended)")) || !strings.HasPrefix(r.Label, words) || strings.Count(q.Options[j].Label, "(Recommended)") > 1 {
					t.Fatalf("option %q for the reply %+v", q.Options[j].Label, r)
				}
				if (d.Multi || len(own) == 0) && rapid.Bool().Draw(t, "picked") {
					shown, own = append(shown, q.Options[j].Label), append(own, r.Label)
				}
			}
			if len(own) > 0 { // a client sends the labels it was given, several joined by ", "
				res.Answers[q.Question] = strings.Join(shown, ", ")
				line := strings.Join(own, ", ")
				if len(it.Question.Decisions) > 1 {
					line = d.Question + " → " + line
				}
				want = append(want, line)
			}
		}
		if got := orcaItemAnswer(ix, it, res); got != strings.Join(want, "\n") {
			t.Fatalf("Orca gets %q, want %q", got, strings.Join(want, "\n"))
		}
	})
}
