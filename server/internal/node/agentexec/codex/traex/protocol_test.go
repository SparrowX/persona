package traex

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
)

const (
	testThreadMain     = "01a00000-0000-7000-8000-00000000000a"
	testThreadGuardian = "01a00000-0000-7000-8000-00000000000b"
	testThreadOld      = "01a00000-0000-7000-8000-00000000000c"
	testThreadNew      = "01a00000-0000-7000-8000-00000000000d"
)

func testIsShell(prog string) bool {
	if host.ShellProgram(prog) {
		return true
	}
	base := strings.TrimSuffix(strings.ToLower(filepath.Base(prog)), ".exe")
	return base == "powershell" || base == "pwsh"
}

func TestTraexResumedIDFromArgsAndAppServerDetection(t *testing.T) {
	const id = testThreadMain
	managed := func(name string) bool { return filepath.Base(name) == "my-trae" }

	resumeCases := []struct {
		name            string
		argv            []string
		allowAnyProgram bool
		want            string
	}{
		{"traex resume", []string{"traex", "resume", id}, false, id},
		{"traecli resume", []string{"/usr/local/bin/traecli", "resume", id}, false, id},
		{"trae-cli flags before resume", []string{"trae-cli", "--profile", "dev", "-C", "/work/app", "resume", id}, false, id},
		{"flags after resume", []string{"traecli", "resume", "--full-auto", "--model", "gpt-5", id}, false, id},
		{"double dash before id", []string{"traecli", "resume", "--", id}, false, id},
		{"resume flag value", []string{"traecli", "--resume", id}, false, id},
		{"resume flag equals", []string{"traecli", "--resume=" + id}, false, id},
		{"resume subcommand session-id", []string{"traecli", "resume", "--session-id", id}, false, id},
		{"resume subcommand thread-id equals", []string{"traecli", "resume", "--thread-id=" + id}, false, id},
		{"node script wrapper", []string{"node", "--no-warnings", "/opt/traecli/bin/traecli.js", "resume", id}, false, id},
		{"env wrapper", []string{"env", "TRAE_HOME=/tmp/x", "traecli", "resume", id}, false, id},
		{"managed launcher", []string{"/opt/bin/my-trae", "resume", id}, false, id},
		{"custom launcher allowed on host traex pane", []string{"tx", "resume", id}, true, id},
		{"custom launcher rejected on unknown pane", []string{"tx", "resume", id}, false, ""},
		{"claude rejected on unknown pane", []string{"claude", "--resume", id}, false, ""},
		{"codex rejected on unknown pane", []string{"codex", "resume", id}, false, ""},
		{"shell always rejected", []string{"-zsh", "resume", id}, true, ""},
		{"pwsh shell always rejected", []string{"pwsh.exe", "resume", id}, true, ""},
		{"uuid in prompt ignored", []string{"traecli", "inspect " + id}, false, ""},
		{"exec subcommand ignored", []string{"traecli", "exec", "resume", id}, false, ""},
		{"resume last ignored", []string{"traecli", "resume", "--last"}, false, ""},
		{"app-server ignored", []string{"traecli", "app-server", "--listen", "unix:///tmp/trae.sock"}, false, ""},
		{"invalid id ignored", []string{"traecli", "resume", "not-a-valid-uuid"}, false, ""},
	}
	for _, tc := range resumeCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ResumedIDFromArgs(tc.argv, tc.allowAnyProgram, managed, testIsShell); got != tc.want {
				t.Fatalf("ResumedIDFromArgs(%q, %v) = %q, want %q", tc.argv, tc.allowAnyProgram, got, tc.want)
			}
		})
	}

	serverCases := []struct {
		name string
		argv []string
		want bool
	}{
		{"traecli app-server", []string{"traecli", "app-server", "--listen", "unix:///tmp/trae.sock"}, true},
		{"traex with config flag", []string{"/opt/bin/traex", "-c", "model=x", "app-server"}, true},
		{"node app-server", []string{"node", "/opt/traecli/cli.js", "app-server", "--stdio"}, true},
		{"dedicated app-server binary", []string{"/opt/bin/trae-app-server", "--stdio"}, true},
		{"resume client", []string{"traecli", "resume", id}, false},
		{"prompt mentioning app-server", []string{"traecli", "fix app-server startup"}, false},
		{"positional after double dash", []string{"traecli", "--", "app-server"}, false},
	}
	for _, tc := range serverCases {
		t.Run(tc.name, func(t *testing.T) {
			if got := AppServerArgs(tc.argv); got != tc.want {
				t.Fatalf("AppServerArgs(%q) = %v, want %v", tc.argv, got, tc.want)
			}
		})
	}
}
