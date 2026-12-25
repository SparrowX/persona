package modelswitch_test

import (
	"maps"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

// A local launcher's environment is what its owner wrote and nothing of Persona's: the program chooses its gateway,
// sign-in and models (#4406).
func TestLocalLauncherEnvironmentIsTheOwnersOnly(t *testing.T) {
	t.Setenv("HOME", "/home/someone")
	l := proto.ManagedLauncher{Name: "mycc", Agent: "claude", Local: true, Model: "opus"}
	if env := modelswitch.ProviderEnv(l, "opus", "high", false); len(env) != 0 {
		t.Fatalf("no environment written: got %v", slices.Sorted(maps.Keys(env)))
	}
	if clear := modelswitch.EnvClearFor(l); len(clear) != 0 {
		t.Fatalf("nothing to clear: %v", clear)
	}
	l.Env = "CLAUDE_CONFIG_DIR=~/.claude-own\nCLAUDE_CODE_EFFORT_LEVEL=high"
	env := modelswitch.ProviderEnv(l, "", "", false)
	if env["CLAUDE_CONFIG_DIR"] != "/home/someone/.claude-own" || env["CLAUDE_CODE_EFFORT_LEVEL"] != "high" || len(env) != 2 {
		t.Fatalf("env = %v", env)
	}
	if env := modelswitch.ProviderEnv(l, "", "", true); env["CLAUDE_CODE_EFFORT_LEVEL"] != "" {
		t.Fatal("a main conversation sets its own effort")
	}
	if clear := modelswitch.EnvClearFor(l); !slices.Equal(slices.Sorted(slices.Values(clear)), []string{"CLAUDE_CODE_EFFORT_LEVEL", "CLAUDE_CONFIG_DIR"}) {
		t.Fatalf("clear = %v", clear)
	}
	// A tier alias goes to the program as it is, behind a gateway its environment names too.
	l.Env = "ANTHROPIC_BASE_URL=https://gateway.example.com"
	if got := modelswitch.ProviderModelArg(l, "opus"); got != "opus" {
		t.Fatalf("model argument = %q, want opus", got)
	}
}
