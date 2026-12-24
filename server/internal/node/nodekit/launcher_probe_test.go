package nodekit

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

// A launcher the shell finds as a file is reported, never run, whether the shell finds it for the name itself or a
// launcher's function forwards to it (`function mycc { command mycc "$@"; }`, #40403).
func TestLauncherProbeDoesNotRunAFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("bash and zsh login shells: a Windows node probes with PowerShell")
	}
	probeArgs := []string{"--model", "m-1"}
	command := "mycc --model m-1"
	for _, shell := range []string{"bash", "zsh"} {
		t.Run(shell, func(t *testing.T) {
			path, err := exec.LookPath(shell)
			if err != nil {
				t.Skip("no " + shell)
			}
			// probe runs mycc's probe in shell with defs in its rc file and, on PATH, a script mycc and a fake claude
			// that record each run; neither may run.
			probe := func(t *testing.T, defs string) (agent, file string, args []string, env, base map[string]string, unset []string, called bool, script string) {
				t.Helper()
				home := t.TempDir()
				bin := filepath.Join(home, "bin")
				if err := os.Mkdir(bin, 0o700); err != nil {
					t.Fatal(err)
				}
				for name, body := range map[string]string{
					"claude":  "#!/bin/sh\necho claude >> \"$HOME/runs\"\n",
					"mycc":    "#!/bin/sh\necho mycc >> \"$HOME/runs\"\nexec claude \"$@\"\n",
					"mytoken": "#!/bin/sh\necho token-from-helper\n",
				} {
					if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o700); err != nil {
						t.Fatal(err)
					}
				}
				rc := "export PATH=\"$HOME/bin:$PATH\"\nexport MYCC_FROM_RC=1\nexport ANTHROPIC_MODEL=from-the-rc\n" + defs + "\n"
				if err := os.WriteFile(filepath.Join(home, map[string]string{"bash": ".bashrc", "zsh": ".zshrc"}[shell]), []byte(rc), 0o600); err != nil {
					t.Fatal(err)
				}
				cmd := exec.CommandContext(context.Background(), path, "-ic", LauncherProbeScript("mycc", command))
				cmd.Env = []string{"HOME=" + home, "ZDOTDIR=" + home, "PATH=/usr/bin:/bin", "USER=tester", "TERM=dumb"}
				out, err := cmd.Output()
				if err != nil {
					t.Fatalf("%v:\n%s", err, out)
				}
				if runs, _ := os.ReadFile(filepath.Join(home, "runs")); len(runs) != 0 {
					t.Errorf("the probe ran: %q", runs)
				}
				agent, file, args, env, base, unset, called = ParseLauncherProbe(string(out))
				return agent, file, args, env, base, unset, called, filepath.Join(bin, "mycc")
			}

			t.Run("the shell finds the file", func(t *testing.T) {
				agent, file, args, env, base, _, called, script := probe(t, "")
				if agent != "" || file != script || called || len(args) != 0 || len(env) != 0 || base["MYCC_FROM_RC"] != "1" {
					t.Fatalf("agent %q, file %q, called %v, args %q, env %q", agent, file, called, args, env)
				}
			})

			t.Run("a function forwards arguments and environment", func(t *testing.T) {
				agent, file, args, env, base, unset, called, script := probe(t, `function mycc {
  export ANTHROPIC_AUTH_TOKEN=from-the-function
  unset MYCC_FROM_RC ANTHROPIC_MODEL
  MYCC_PREFIX=1 ANTHROPIC_BASE_URL=https://gw.example.com command mycc --teammate-mode in-process "$@"
}`)
				want := append([]string{"--teammate-mode", "in-process"}, probeArgs...)
				if agent != "" || file != script || !called || !slices.Equal(args, want) {
					t.Fatalf("agent %q, file %q, called %v, args %q", agent, file, called, args)
				}
				if env["ANTHROPIC_AUTH_TOKEN"] != "from-the-function" || env["ANTHROPIC_BASE_URL"] != "https://gw.example.com" || env["MYCC_PREFIX"] != "1" {
					t.Errorf("env %q", env)
				}
				if base["MYCC_FROM_RC"] != "1" || !slices.Equal(unset, []string{"ANTHROPIC_MODEL", "MYCC_FROM_RC"}) {
					t.Errorf("unset %q", unset)
				}
				// The file's own values go over the function's, and what it sets again is no longer taken away.
				over, still := LauncherProbeOver(env, map[string]string{"ANTHROPIC_MODEL": "from-the-file", "MYCC_PREFIX": "2"}, unset)
				if over["ANTHROPIC_AUTH_TOKEN"] != "from-the-function" || over["ANTHROPIC_MODEL"] != "from-the-file" || over["MYCC_PREFIX"] != "2" ||
					!slices.Equal(still, []string{"MYCC_FROM_RC"}) {
					t.Errorf("over %q, unset %q", over, still)
				}
			})

			t.Run("a function passes no arguments", func(t *testing.T) {
				_, file, args, _, _, _, called, script := probe(t, `function mycc { command mycc; }`)
				if file != script || !called || len(args) != 0 {
					t.Fatalf("file %q, called %v, args %q", file, called, args)
				}
			})

			t.Run("a call of the same name after an agent", func(t *testing.T) {
				agent, file, args, _, _, _, called, script := probe(t, `function mycc { (claude --version); command mycc "$@"; }`)
				if agent != "" || file != script || !called || !slices.Equal(args, probeArgs) {
					t.Fatalf("agent %q, file %q, called %v, args %q", agent, file, called, args)
				}
			})

			t.Run("an agent after a call of the same name", func(t *testing.T) {
				agent, file, args, _, _, _, called, _ := probe(t, `function mycc { (command mycc warm-up); claude "$@"; }`)
				if agent != "claude" || file != "" || called || !slices.Equal(args, probeArgs) {
					t.Fatalf("agent %q, file %q, called %v, args %q", agent, file, called, args)
				}
			})

			t.Run("another command runs through command first", func(t *testing.T) {
				agent, file, args, env, _, _, _, _ := probe(t,
					`function mycc { local token; token=$(command mytoken); env ANTHROPIC_AUTH_TOKEN=$token claude "$@"; }`)
				if agent != "claude" || file != "" || env["ANTHROPIC_AUTH_TOKEN"] != "token-from-helper" || !slices.Equal(args, probeArgs) {
					t.Fatalf("agent %q, file %q, args %q, token %q", agent, file, args, env["ANTHROPIC_AUTH_TOKEN"])
				}
			})
		})
	}
}
