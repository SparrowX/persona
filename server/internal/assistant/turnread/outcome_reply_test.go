package turnread_test

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/proto"
)

// leadInTurn is a turn that ends on a line that only leads into the tool calls after it, with no text after them.
func leadInTurn(before ...proto.Item) []proto.Item {
	items := append([]proto.Item{{Kind: proto.KindText, Role: "user", Text: "Clear the scratch directory."}}, before...)
	return append(items,
		proto.Item{Kind: proto.KindText, Role: "assistant", Text: "Let me check what's left in it before deleting it:"},
		proto.Item{Kind: proto.KindToolUse, Role: "assistant", ToolName: "Bash", Text: "ls /tmp/scratch"},
		proto.Item{Kind: proto.KindToolResult, Role: "user", Text: "a.txt"})
}

// A text followed only by the tool calls it introduces is no reply; an earlier text of the turn that is not one still is,
// and so is a last text no tool call follows, colon or not.
func TestOutcomeReplySkipsLeadIn(t *testing.T) {
	if reply, leadIn := turnread.OutcomeReply(leadInTurn()); reply != "" || !leadIn {
		t.Fatalf("lead-in only = %q, %v; want none", reply, leadIn)
	}
	report := "Done: PR https://github.com/o/r/pull/7 merged, the live check passed.\n\nNothing else is open."
	if reply, leadIn := turnread.OutcomeReply(leadInTurn(proto.Item{Kind: proto.KindText, Role: "assistant", Text: report},
		proto.Item{Kind: proto.KindToolUse, Role: "assistant", ToolName: "Bash"})); reply != report || !leadIn {
		t.Fatalf("report before the lead-in = %q, %v", reply, leadIn)
	}
	for _, text := range []string{"Here is what changed:", "修好了，PR 已合并。"} {
		items := []proto.Item{{Kind: proto.KindToolUse, Role: "assistant"}, {Kind: proto.KindText, Role: "assistant", Text: text}}
		if reply, leadIn := turnread.OutcomeReply(items); reply != text || leadIn {
			t.Fatalf("last text %q = %q, %v", text, reply, leadIn)
		}
	}
	// "：" and "…" lead in as ":" does; a sentence that ends otherwise followed by a tool call is still the reply.
	for text, want := range map[string]bool{"我先看看还剩什么：": true, "Checking the logs…": true, "**Next:**": true, "All done.": false} {
		items := []proto.Item{{Kind: proto.KindText, Role: "assistant", Text: text}, {Kind: proto.KindToolUse, Role: "assistant"}}
		if reply, leadIn := turnread.OutcomeReply(items); leadIn != want || (reply == "") != want {
			t.Fatalf("%q = %q, %v; want lead-in %v", text, reply, leadIn, want)
		}
	}
}

// A turn that ended with nothing to say has no answer, whatever the agent wrote on the way: what it answered in the turn
// before stands.
func TestQuietTurnHasNoReply(t *testing.T) {
	said := func(text string, quiet bool) proto.Item {
		return proto.Item{Kind: proto.KindText, Role: "assistant", Text: text, CodexHeartbeatQuiet: quiet}
	}
	ask := proto.Item{Kind: proto.KindText, Role: "user", Text: "Check the inbox."}
	report := []proto.Item{ask, said("All merged.", false)}
	quiet := []proto.Item{ask, said("Three new mails.", false), {Kind: proto.KindToolUse, Role: "assistant"}, said("Nothing to report.", true)}
	if !turnread.Quiet(quiet) || turnread.Quiet(report) || turnread.Quiet(nil) {
		t.Fatal("which turn was quiet")
	}
	if got, reply := turnread.Exchange(quiet); got != ask.Text || reply != "" || turnread.ReplyItem(quiet).Text != "" {
		t.Fatalf("a quiet turn answered %q", reply)
	}
	if reply, leadIn := turnread.OutcomeReply(quiet); reply != "" || leadIn {
		t.Fatalf("a quiet turn came to %q, %v", reply, leadIn)
	}
	// A page shown after the marker is an answer, one without words: nothing before it is taken for them.
	shown := append(slices.Clone(quiet), proto.Item{Kind: proto.KindVisualization, Role: "assistant"})
	if reply, _ := turnread.OutcomeReply(shown); turnread.Quiet(shown) || reply != "" || turnread.ReplyItem(shown).Text != "" {
		t.Fatalf("a page after the marker: quiet %v, came to %q", turnread.Quiet(shown), reply)
	}
	if turnread.Silent(quiet) {
		t.Fatal("a quiet turn is no failed one")
	}
	if before, turn := turnread.Answering(report, quiet); len(before) != 0 || turnread.ReplyItem(turn).Text != "All merged." {
		t.Fatalf("the answer after a quiet turn: %+v", turn)
	}
	if before, turn := turnread.Answering(quiet, report); len(before) != len(quiet) || turnread.ReplyItem(turn).Text != "All merged." {
		t.Fatalf("the answer after an ordinary turn: %+v", turn)
	}
	if _, turn := turnread.Answering(nil, quiet); !turnread.Quiet(turn) {
		t.Fatal("a quiet turn with none before it")
	}
}
