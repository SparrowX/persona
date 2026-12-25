package channelpace

import (
	"strings"
	"testing"
)

// A turn that ended without words says why, when the conversation says; otherwise the plain line as before.
func TestEmptyAnswerSaysWhyItStopped(t *testing.T) {
	if got := EmptyAnswer("zh-Hans", "API 错误：overloaded"); got != "这一轮没有文字回答就停了：API 错误：overloaded" {
		t.Fatalf("with a reason: %q", got)
	}
	if got := EmptyAnswer("zh-Hans", " "); got != "（这一轮没有文字回答）" {
		t.Fatalf("without: %q", got)
	}
	if got := EmptyAnswer("en", "已中断"); !strings.Contains(got, "stopped without a text answer: 已中断") {
		t.Fatalf("en: %q", got)
	}
}
