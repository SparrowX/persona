package channel

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// A conversation titled by a clip of its first message (a node from before titles were stripped first) asked in a
// channel: the bracketed title has no injected tag, whole or cut off.
func TestAskTextTitleWithoutInjectedBlocks(t *testing.T) {
	q := []proto.Question{{Question: "Codebase 扩展 1.1.1 已经合并，要发版吗？", Header: "Codebase",
		Options: []proto.QuestionOption{{Label: "发"}, {Label: "先不发"}}}}
	input, _ := json.Marshal(map[string]any{"questions": q})
	for title, want := range map[string]string{
		`<persona-context kind="context" title="別の…`:                      "【demo】",
		`<persona-context kind="context" title="接上旧主对话" url="">` + "\n摘要": "【接上旧主对话】",
		"<persona-con…": "【demo】",
		"修一下登录":         "【修一下登录】",
	} {
		ix := proto.Interaction{ID: "ix_1", Kind: proto.IxQuestion, SessionTitle: title, Cwd: "/work/demo", ToolName: "AskUserQuestion",
			ToolInput: input, Questions: q}
		text, ok := AskText(i18n.ZhHans, ix, NewAsk("feishu", ix, time.Now()))
		if !ok || !strings.HasPrefix(text, want) || strings.Contains(text, "context") {
			t.Errorf("title %q: text = %q, want it to start with %q", title, text, want)
		}
		// An ask kept from before (its title not cleaned) reads the same.
		old := &Ask{ID: ix.ID, Kind: ix.Kind, Title: title, Questions: q}
		if text, _ := AskText(i18n.ZhHans, ix, old); strings.Contains(text, "context") {
			t.Errorf("kept ask titled %q: text = %q", title, text)
		}
	}
}

func TestAskTextShowsBodyAndAnswersByQuestion(t *testing.T) {
	const question = "Proceed?"
	q := proto.Question{Question: question, BodyFormat: "markdown",
		Body:    "**Draft wording**\n\n" + strings.Repeat("\U0001F4DD", 300) + " hidden-tail",
		Options: []proto.QuestionOption{{Label: "Wait"}}}
	ix := proto.Interaction{Kind: proto.IxQuestion, Questions: []proto.Question{q}}
	ask := NewAsk("examplechat", ix, time.Now())
	message, answerable := AskText(i18n.En, ix, ask)
	_, text, headline := strings.Cut(message, question+"\n\n")
	body, _, options := strings.Cut(text, "\n\n1. Wait")
	if !answerable || !headline || !options || !strings.HasPrefix(body, "Draft wording\n") ||
		!strings.HasSuffix(body, "…") || len(body) > maxQuestionBodyBytes || !utf8.ValidString(body) || strings.Contains(message, "hidden-tail") {
		t.Fatalf("message did not put the bounded body between the headline and options: %q", message)
	}
	answer, done, _ := ReadAnswer(i18n.En, ask, "1")
	if !done || len(answer.Answers) != 1 || answer.Answers[question] != "Wait" {
		t.Fatalf("channel reply did not resolve the question by its headline: %+v", answer)
	}
}

// A card Orca alone takes the answer to is told in a channel to read: what it asks with its choices, and where to
// answer it, never how to reply.
func TestAskTextOfACardToRead(t *testing.T) {
	where := i18n.T(i18n.En, "card-answer_in.orca")
	for _, tc := range []struct {
		ix   proto.Interaction
		want string
	}{
		{proto.Interaction{Kind: proto.IxQuestion, Questions: []proto.Question{{Question: "Which branch?",
			Options: []proto.QuestionOption{{Label: "main", Description: "the default"}, {Label: "release"}}}}}, "Which branch?\n• main — the default\n• release"},
		{proto.Interaction{Kind: proto.IxPermission, ToolName: "Bash", Summary: "rm -rf build"}, "Bash\nrm -rf build"},
		{proto.Interaction{Kind: proto.IxPlan, Plan: "1. Read it"}, "1. Read it"},
	} {
		tc.ix.TerminalOnly, tc.ix.AnswerIn = true, proto.AnswerAppOrca
		text, answerable := AskText(i18n.En, tc.ix, NewAsk("examplechat", tc.ix, time.Now()))
		if answerable || text != tc.want+"\n\n"+where {
			t.Errorf("%s: %v %q, want %q and where to answer", tc.ix.Kind, answerable, text, tc.want)
		}
	}
}
