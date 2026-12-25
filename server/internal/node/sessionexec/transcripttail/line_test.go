package transcripttail

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/transcript"
)

func TestLineLargeHumanPromptResetsUpstreamStreak(t *testing.T) {
	var tm transcript.Meta
	tm.UpstreamErrorStreak = 2
	line := []byte(`{"type":"user","uuid":"u-large","message":{"role":"user","content":"` +
		strings.Repeat("pasted text ", 800) + ` auto-continue"}}`)
	if len(line) <= 8<<10 {
		t.Fatalf("test line is %d bytes, want over 8 KiB", len(line))
	}
	Line(line, &tm, nil)
	if tm.UpstreamErrorStreak != 0 {
		t.Fatalf("a human paste mentioning auto-continue kept the streak at %d", tm.UpstreamErrorStreak)
	}
}
