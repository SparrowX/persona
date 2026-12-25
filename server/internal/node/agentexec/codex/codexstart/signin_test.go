package codexstart_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
)

const (
	codexSignIn = "  Welcome to Codex, OpenAI's command-line coding agent\n\n" +
		"  Sign in with ChatGPT to use Codex as part of your paid plan\n  or connect an API key for usage-based billing\n\n" +
		"› 1. Sign in with ChatGPT\n     Usage included with paid plans\n" +
		"  2. Sign in with Device Code\n     Sign in from another device with a one-time code\n" +
		"  3. Sign in another way\n\n  Press enter to continue\n"
	codexSignInOlder = "  Sign in with ChatGPT to use Codex as part of your paid plan\n\n" +
		"> 1. Sign in with ChatGPT\n     Usage included with paid plans\n" +
		"  2. Provide your own API key\n     Pay for what you use\n\n  Press Enter to continue\n"
	codexTrust0167 = "\n  Folder access\n  /private/tmp/codex-trust-2351\n\n" +
		"  Trust this folder? Codex can read, edit, and run files here, subject to your permission settings. Folder settings can run code automatically, even without a model request. Continue only if you trust these\n" +
		"  files. Your trust decision will be saved.\n\n" +
		"› 1. Trust and continue\n  2. Back to Agent Command Center\n\n  enter continue · esc back\n"
)

// Migrated verbatim from node/codex_start_signin_test.go (Refs #41307, W13-5F).
// SignInScreen knows the sign-in screen by its "Sign in with …" choice under a cursor, and no other screen.
func TestCodexSignInScreen(t *testing.T) {
	for name, tc := range map[string]struct {
		screen string
		want   bool
	}{
		"sign-in":           {codexSignIn, true},
		"older sign-in":     {codexSignInOlder, true},
		"cursor further on": {strings.Replace(strings.Replace(codexSignIn, "› 1.", "  1.", 1), "  3. Sign", "› 3. Sign", 1), true},
		"no cursor drawn":   {strings.Replace(codexSignIn, "› 1.", "  1.", 1), false},
		"trust dialog":      {codexTrust0167, false},
		"update prompt":     {"  ✨ Update available! 0.166.0 -> 0.167.0\n\n› 1. Update now\n  2. Skip\n  3. Skip until next version\n\n  Press enter to continue\n", false},
		"another dialog":    {"  Pick a color theme\n\n› 1. Dark\n  2. Light\n\n  Press enter to continue\n", false},
		"message quoting it": {"› 1. Sign in with ChatGPT\n  2. Sign in with Device Code\n\n• Those are Codex's sign-in choices.\n\n" +
			"› Ask Codex to do anything\n\n  gpt-6 default · ~/proj\n", false},
		"composer": {"› Ask Codex to do anything\n\n  gpt-6 default · ~/proj\n", false},
	} {
		if got := codexstart.SignInScreen(tc.screen); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}
