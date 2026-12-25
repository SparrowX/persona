package pushburst_test

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hub/pushburst"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestInteractionPayloadCategory(t *testing.T) {
	want := map[string]string{
		proto.IxPermission: "INTERACTION_PERMISSION", proto.IxPlan: "INTERACTION_PLAN",
		proto.IxQuestion: "INTERACTION_QUESTION", proto.IxScreen: "INTERACTION_SCREEN",
	}
	for kind, cat := range want {
		occurrence := time.Date(2026, 1, 2, 3, 4, 5, 123456789, time.UTC)
		p := pushburst.InteractionPayloadIn(i18n.Default, proto.Interaction{ID: "ix1", Kind: kind, MachineID: "m", SessionID: "s", SessionTitle: "t", CreatedAt: occurrence}, "box")
		aps := p["aps"].(map[string]any)
		if aps["category"] != cat {
			t.Errorf("%s: category %v, want %s", kind, aps["category"], cat)
		}
		// The buttons resolve this id; the tap opens machine/session.
		if p["interaction_id"] != "ix1" || p["machine_id"] != "m" || p["session_id"] != "s" {
			t.Errorf("%s: ids %v", kind, p)
		}
		if p["interaction_created_at"] != occurrence.Format(time.RFC3339Nano) {
			t.Errorf("%s: occurrence %v, want %s", kind, p["interaction_created_at"], occurrence.Format(time.RFC3339Nano))
		}
	}
}

// The push of a card to read has no answer buttons and no one-tap answer, and one Orca alone takes the answer to says
// where, in the reader's language; a private one says no more than any private card.
func TestPayloadOfACardToRead(t *testing.T) {
	ask := proto.Interaction{ID: "ix1", Kind: proto.IxQuestion, TerminalOnly: true, AnswerIn: proto.AnswerAppOrca,
		Questions: []proto.Question{{Question: "Which branch?", Options: []proto.QuestionOption{{Label: "main"}, {Label: "release"}}}}}
	run := proto.Interaction{ID: "ix2", Kind: proto.IxPermission, ToolName: "Bash", Summary: "rm -rf build", TerminalOnly: true, AnswerIn: proto.AnswerAppOrca}
	codex, private := ask, run
	codex.AnswerIn, private.Private = "", true
	for _, tc := range []struct {
		name     string
		ix       proto.Interaction
		lang     i18n.Lang
		has, not string
	}{
		{"question", ask, i18n.En, "Which branch?", ""},
		{"permission", run, i18n.ZhHans, "rm -rf build", ""},
		{"its own terminal's", codex, i18n.En, "Which branch?", "Orca"},
		{"private", private, i18n.En, i18n.T(i18n.En, "push.private_card"), "Orca"},
	} {
		p := pushburst.InteractionPayloadIn(tc.lang, tc.ix, "box")
		aps := p["aps"].(map[string]any)
		body := aps["alert"].(map[string]any)["body"].(string)
		if aps["category"] != "INTERACTION_INPUT" || p["ask"] != nil || !strings.Contains(body, tc.has) || tc.not != "" && strings.Contains(body, tc.not) {
			t.Errorf("%s: category %v, ask %v, body %q", tc.name, aps["category"], p["ask"], body)
		}
		if tc.not == "" && !strings.HasSuffix(body, i18n.T(tc.lang, "card-answer_in.orca_push")) {
			t.Errorf("%s: body %q does not say where to answer", tc.name, body)
		}
	}
}
