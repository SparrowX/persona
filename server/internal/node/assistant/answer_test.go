package assistant

import (
	"strings"
	"testing"

	execassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
)

func TestAnswerTextUsesTurnAnswerAndPreservesCutOffError(t *testing.T) {
	report := "今天的进展：第一项已经合并，" + strings.Repeat("第二项在等 CI，第三项需要你决定是否上线。", 12)
	row := execassistant.Snippet(AnswerText(report+"\n\n已经发给它了。", "已经发给它了。"))
	if !strings.HasPrefix(row, "今天的进展：第一项已经合并，") || !strings.HasSuffix(row, "…") {
		t.Fatalf("row %q: want the report's first words, cut", row)
	}
	// A short answer is whole: the report and the closing line.
	if row := execassistant.Snippet(AnswerText("第一项已经合并。\n\n已经发给它了。", "已经发给它了。")); row != "第一项已经合并。 已经发给它了。" {
		t.Fatalf("short row %q", row)
	}
	// An error notice the turn ended on stays the row (the push marks it by its start).
	if row := execassistant.Snippet(AnswerText("第一项已经合并。\n\n已经发给它了。", "API Error: overloaded")); row != "API Error: overloaded" {
		t.Fatalf("error row %q", row)
	}
	// When the tail read held none of the turn's words, lastText is shown.
	if row := execassistant.Snippet(AnswerText("", "fallback line")); row != "fallback line" {
		t.Fatalf("empty answer row %q", row)
	}
}
