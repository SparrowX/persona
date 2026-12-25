//go:build !node_shard || node_agy

package node

import (
	"runtime"
	"testing"
)

// agy's language server is found in the environment of a process under the pane's agy, as agy starts its commands.
func TestReadAgyProcEnv(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("agy's environment is not read on Windows")
	}
	t.Setenv(agyLSAddressEnv, "")
	t.Setenv(agyLSTokenEnv, "")
	// The test binary kept idle, not sleep: macOS's ps -E shows no environment for its own system binaries.
	pid, stop := idleTerminalTestProcess(t, agyLSAddressEnv+"=127.0.0.1:43210", agyLSTokenEnv+"=csrf-env-token")
	var env map[string]string
	waitFor(t, "the child's environment", func() bool {
		env = readAgyProcEnv(pid)
		return env[agyLSTokenEnv] != ""
	})
	if env[agyLSAddressEnv] != "127.0.0.1:43210" || env[agyLSTokenEnv] != "csrf-env-token" {
		t.Fatalf("env %v", env)
	}
	// A process that is not one of agy's commands reads as none (not nil: its environment was read); one that has
	// exited runs nothing. Read once it has started: Linux shows a process still in exec with an empty environment
	// for some microseconds after Start returns, and that reads as unreadable (nil), which keeps a card.
	other, _ := idleTerminalTestProcess(t)
	waitFor(t, "the other process's environment", func() bool {
		env = readAgyProcEnv(other)
		return env != nil
	})
	if len(env) != 0 {
		t.Fatalf("another process: %v", env)
	}
	stop()
	if env := readAgyProcEnv(pid); env == nil || len(env) != 0 {
		t.Fatalf("an exited process: %v", env)
	}
}
