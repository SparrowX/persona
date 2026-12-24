package t3code

import "testing"

func TestT3CodeClaudeProcessLauncher(t *testing.T) {
	const server, launcher, claude = 10, 11, 12
	state := ServerState{PID: server}
	for _, tc := range []struct {
		name                string
		parent, grandparent int
		exe                 string
		args                []string
		want                bool
	}{
		{"direct", server, 1, "", nil, true},
		{"launcher", launcher, server, "/bin/t3", []string{"t3", "__process-launcher"}, true},
		{"different command", launcher, server, "/bin/t3", []string{"t3", "worker"}, false},
		{"spoofed argv", launcher, server, "/other/t3", []string{"t3", "__process-launcher"}, false},
		{"extra argument", launcher, server, "/bin/t3", []string{"t3", "__process-launcher", "worker"}, false},
		{"nested", launcher, 13, "/bin/t3", []string{"t3", "__process-launcher"}, false},
		{"unknown executable", launcher, server, "", []string{"t3", "__process-launcher"}, false},
	} {
		parent := func(pid int) (int, error) {
			if pid == claude {
				return tc.parent, nil
			}
			return tc.grandparent, nil
		}
		argv := func(pid int) ([]string, error) {
			if pid != launcher {
				t.Fatalf("%s: unexpected argv lookup %d", tc.name, pid)
			}
			return tc.args, nil
		}
		exe := func(pid int) string {
			if pid == server {
				return "/bin/t3"
			}
			return tc.exe
		}
		if got := state.LaunchedClaude(claude, parent, argv, exe); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}
