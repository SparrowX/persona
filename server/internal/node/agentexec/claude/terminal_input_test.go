package claude

import "testing"

func TestClaudeTerminalMessageText(t *testing.T) {
	const raw = "!echo shell-prefix-fixture"
	if got := EscapeMessageText(raw); got != " "+raw {
		t.Fatalf("escaped text = %q", got)
	}
	if got := EscapeMessageText(" " + raw); got != " "+raw {
		t.Fatalf("escaping is not idempotent: %q", got)
	}
	if got := EscapeMessageText("ordinary prompt"); got != "ordinary prompt" {
		t.Fatalf("ordinary text changed = %q", got)
	}
	if IsLocalInput(" " + raw) {
		t.Fatal("an escaped shell prefix is still treated as local input")
	}
	if !IsLocalInput(raw) || !IsLocalInput(" /compact") || !IsLocalInput("\t/status") {
		t.Fatal("existing local-command recognition changed")
	}
	if IsLocalInput("hello world") {
		t.Fatal("ordinary prompt was treated as local input")
	}
}
