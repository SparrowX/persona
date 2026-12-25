package assistant

import (
	"strings"
	"testing"
)

// The note asks for one sentence in the user's language before the next tool call: what it is doing, how long or what
// it waits for; it says the work went to the background only when it did.
func TestInterjectNote(t *testing.T) {
	for _, background := range []bool{false, true} {
		text := InterjectNote(background)["text"].(string)
		for _, want := range []string{`title="插话"`, "在调用下一个工具之前", "用用户的语言", "你正在做什么，还要多久或在等什么"} {
			if !strings.Contains(text, want) {
				t.Errorf("background %v: no %q in\n%s", background, want, text)
			}
		}
		if got := strings.Contains(text, "已经转到后台"); got != background {
			t.Errorf("background %v: says it went to the background: %v\n%s", background, got, text)
		}
	}
}

// Only a busy Claude on the CLI whose init named a Claude Code with background_tasks interjects; any busy Claude on the
// CLI takes a message mid-turn.
func TestAssistantInterjects(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		agent, v               string
		busy, expects, midTurn bool
	}{
		{"busy", "claude", "2.1.139", true, true, true},
		{"idle", "claude", "2.1.322", false, false, false},
		{"before init", "claude", "", true, false, true},
		{"old", "claude", "2.1.138", true, false, true},
		{"codex", "codex", "2.1.322", true, false, false},
	} {
		if got := Interjects(tc.agent, tc.v, tc.busy, false); got != tc.expects {
			t.Errorf("%s: interjects %v, want %v", tc.name, got, tc.expects)
		}
		if got := MidTurn(tc.agent, tc.busy, false); got != tc.midTurn {
			t.Errorf("%s: midTurn %v, want %v", tc.name, got, tc.midTurn)
		}
	}
}
