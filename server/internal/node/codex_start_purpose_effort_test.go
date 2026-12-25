//go:build !node_shard || node_codex

package node

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestCodexStartUsesThePurposeEffort(t *testing.T) {
	withCodexLaunchers(t, map[string][]string{"cx": {"codex", "-c", "model_reasoning_effort=low"}})
	n, _, _, _ := codexStartHerdr(t, 0)
	_, err := request(t, n, "session.start", map[string]any{"cwd": "~/proj", "launcher": "cx", "prompt": "hello", "effort": "high"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"codex", "-c", "model_reasoning_effort=low", "-c", "model_reasoning_effort=high"}
	if strings.Join(ran, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("runs %q, want %q", ran, want)
	}
}

func TestCodexStartRejectsInvalidPurposeEffort(t *testing.T) {
	withCodexLaunchers(t, map[string][]string{"codex": {"codex"}})
	n, _, _, cmds := codexStartHerdr(t, 0)
	_, err := request(t, n, "session.start", map[string]any{"cwd": "~/proj", "launcher": "codex", "prompt": "hello", "effort": "invalid"})
	if err == nil || !strings.Contains(err.Error(), "unknown effort") {
		t.Fatalf("invalid effort: %v", err)
	}
	if len(*cmds) != 0 {
		t.Fatalf("started with invalid effort: %q", *cmds)
	}
}

// An effort Codex's own config already sets is not passed again: the -c would only take the start off the shared
// app-server, into a process with the pane's environment (#4860). A different effort is still passed.
func TestCodexStartLeavesOutAnEffortCodexAlreadyRuns(t *testing.T) {
	for _, tc := range []struct {
		effort string
		model  string
		want   []string
	}{
		{"high", "", []string{"codex"}},
		{"max", "", []string{"codex", "-c", "model_reasoning_effort=max"}},
		{"high", "gpt-6", []string{"codex", "--model", "gpt-6"}},
		{"max", "gpt-6", []string{"codex", "--model", "gpt-6", "-c", "model_reasoning_effort=max"}},
	} {
		t.Run(tc.effort+"/"+tc.model, func(t *testing.T) {
			withCodexLaunchers(t, map[string][]string{"codex": {"codex"}})
			n, _, cwd, _ := codexStartHerdr(t, 0)
			t.Setenv("HOME", n.home)
			t.Setenv("ZDOTDIR", n.home)
			codexOnPath(t, n.home)
			writeFile(t, filepath.Join(cwd, ".git", "HEAD"), "ref: refs/heads/main\n")
			writeFile(t, filepath.Join(n.codexHome(), "config.toml"), "model = \"gpt-6\"\nmodel_reasoning_effort = \"high\"\n\n[features]\nhooks = true\n")
			_, err := request(t, n, "session.start", map[string]any{"cwd": "~/proj", "launcher": "codex", "prompt": "hello", "effort": tc.effort, "model": tc.model})
			if err != nil {
				t.Fatal(err)
			}
			if strings.Join(ran, "\x00") != strings.Join(tc.want, "\x00") {
				t.Fatalf("runs %q, want %q", ran, tc.want)
			}
		})
	}
}

func TestCodexStartKeepsTierEffortOverNativeShellFunction(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("native Codex starts do not resolve shell functions on Windows")
	}
	for _, shell := range []string{"bash", "zsh"} {
		for _, flags := range []string{"-p fast", "-c model_reasoning_effort=low"} {
			t.Run(shell+"/"+flags, func(t *testing.T) {
				if _, err := exec.LookPath(shell); err != nil {
					t.Skip("no " + shell)
				}
				withCodexLaunchers(t, map[string][]string{"codex": {"codex"}})
				n, _, cwd, _ := codexStartHerdr(t, 0)
				t.Setenv("HOME", n.home)
				t.Setenv("ZDOTDIR", n.home)
				t.Setenv("SHELL", "/bin/"+shell)
				writeFile(t, filepath.Join(n.home, "."+shell+"rc"),
					`codex() { HTTPS_PROXY=http://proxy.example:8080 command codex `+flags+` "$@"; }`+"\n")
				writeFile(t, filepath.Join(cwd, ".git", "HEAD"), "ref: refs/heads/main\n")
				writeFile(t, filepath.Join(n.codexHome(), "config.toml"), "model_reasoning_effort = \"high\"\n")
				_, err := request(t, n, "session.start", map[string]any{
					"cwd": "~/proj", "launcher": "codex", "prompt": "hello", "effort": "high",
				})
				if err != nil {
					t.Fatal(err)
				}
				want := []string{"codex", "-c", "model_reasoning_effort=high"}
				if strings.Join(ran, "\x00") != strings.Join(want, "\x00") {
					t.Fatalf("runs %q, want tier effort after the shell function's flags: %q", ran, want)
				}
			})
		}
	}
}
