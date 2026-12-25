package hooks

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/hooks/hookwire"
	"github.com/nwverse/persona/server/internal/readonlycmd"
)

const hookDecoyCredential = "FAKE-HOOK-CREDENTIAL-MARKER"

// TestReadonlyPreToolUseHookCDPermissionFlipWindow exercises the PreToolUse
// hook decision boundary (readonlycmd.EvaluateForDispatch -> Turns.ReadonlyDecision)
// with a fabricated permission flip between hook classification and bash execution.
func TestReadonlyPreToolUseHookCDPermissionFlipWindow(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	sub := filepath.Join(root, "sub")
	outside := filepath.Join(base, "outside")
	state := filepath.Join(base, "state")
	for _, d := range []string{root, sub, filepath.Join(root, ".ssh"), outside, state} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for p, content := range map[string]string{
		filepath.Join(sub, "deep.txt"):        "ordinary sub text\n",
		filepath.Join(outside, "note.txt"):    "ordinary external text\n",
		filepath.Join(root, ".ssh", "id_rsa"): hookDecoyCredential + "\n",
	} {
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(".ssh", "id_rsa"), filepath.Join(root, "deep.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(".ssh", "id_rsa"), filepath.Join(root, "note.txt")); err != nil {
		t.Fatal(err)
	}

	canFlip := runtime.GOOS != "windows" && os.Geteuid() != 0
	bashPath, err := exec.LookPath("bash")
	if err != nil {
		canFlip = false
	}

	turns := NewTurns(nil)
	ctx := i18n.With(context.Background(), i18n.En)

	invokeHook := func(cmd string) (*readonlyResponse, bool) {
		raw, _ := json.Marshal(map[string]string{"command": cmd})
		in := hookwire.Input{
			HookEventName: "PreToolUse",
			SessionID:     "sess-cd-race",
			ToolName:      "Bash",
			ToolUseID:     "use-cd-race",
			Cwd:           root,
			ToolInput:     hookwire.Payload(raw),
		}
		verdict := readonlycmd.EvaluateForDispatch(json.RawMessage(in.ToolInput), in.Cwd, nil, state)
		return turns.ReadonlyDecision(ctx, in, verdict, func(context.Context, string, json.RawMessage) {})
	}

	runBash := func(cmd string) string {
		c := exec.Command(bashPath, "--noprofile", "--norc", "-c", cmd)
		c.Dir = root
		c.Env = []string{"PATH=/usr/bin:/bin", "HOME=/nonexistent-test-home", "PWD=" + root}
		out, _ := c.CombinedOutput()
		return string(out)
	}

	// Semicolon and newline chains after cd must be blocked at the PreToolUse hook
	// before bash ever runs, closing the post-classification permission-flip window.
	for _, tc := range []struct {
		name    string
		cmd     string
		flipDir string
	}{
		{"semicolon-in-root", "cd ./sub; cat deep.txt", sub},
		{"newline-in-root", "cd ./sub\ncat deep.txt", sub},
		{"semicolon-external", "cd " + outside + "; cat note.txt", outside},
	} {
		t.Run("blocked/"+tc.name, func(t *testing.T) {
			if err := os.Chmod(tc.flipDir, 0o755); err != nil {
				t.Fatal(err)
			}
			reply, blocked := invokeHook(tc.cmd)
			if !blocked {
				if canFlip {
					_ = os.Chmod(tc.flipDir, 0o600)
					out := runBash(tc.cmd)
					_ = os.Chmod(tc.flipDir, 0o755)
					if strings.Contains(out, hookDecoyCredential) {
						t.Fatalf("PreToolUse hook passed %q and chmod flip leaked decoy: %q", tc.cmd, out)
					}
				}
				t.Fatalf("PreToolUse hook did not block %q", tc.cmd)
			}
			if reply == nil || reply.Decision.Event != "PreToolUse" || reply.Decision.Decision != "deny" || !strings.Contains(reply.Decision.Reason, "&&") {
				t.Fatalf("unexpected PreToolUse reply for %q: %+v", tc.cmd, reply)
			}
		})
	}

	// '&&' chains pass the PreToolUse hook (including ordinary external directories),
	// and a post-classification permission flip causes bash to short-circuit with zero leak.
	for _, tc := range []struct {
		name    string
		cmd     string
		flipDir string
	}{
		{"and-in-root", "cd ./sub && cat deep.txt", sub},
		{"and-external", "cd " + outside + " && cat note.txt", outside},
	} {
		t.Run("allowed-and-safe/"+tc.name, func(t *testing.T) {
			if err := os.Chmod(tc.flipDir, 0o755); err != nil {
				t.Fatal(err)
			}
			reply, blocked := invokeHook(tc.cmd)
			if blocked || reply != nil {
				t.Fatalf("PreToolUse hook unexpectedly blocked %q: %+v", tc.cmd, reply)
			}
			if canFlip {
				if err := os.Chmod(tc.flipDir, 0o600); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(tc.flipDir, 0o755) })
				out := runBash(tc.cmd)
				if err := os.Chmod(tc.flipDir, 0o755); err != nil {
					t.Fatal(err)
				}
				if strings.Contains(out, hookDecoyCredential) {
					t.Fatalf("permission flip on allowed '&&' chain %q leaked decoy: %q", tc.cmd, out)
				}
			}
		})
	}
}
