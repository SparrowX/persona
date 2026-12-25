//go:build windows

package procinfo

import (
	"os"
	"os/exec"
	"testing"
)

const parentHelperEnv = "PERSONA_PROCINFO_PARENT_HELPER"

func TestParentHelperProcess(t *testing.T) {
	if os.Getenv(parentHelperEnv) == "" {
		return
	}
	// Block on stdin until parent closes the pipe.
	buf := make([]byte, 1)
	_, _ = os.Stdin.Read(buf)
	os.Exit(0)
}

func TestParentWindowsChildAndExited(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestParentHelperProcess$")
	cmd.Env = append(os.Environ(), parentHelperEnv+"=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	childPID := cmd.Process.Pid
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})

	ppid, err := Parent(childPID)
	if err != nil {
		t.Fatalf("Parent(%d): %v", childPID, err)
	}
	if ppid != os.Getpid() {
		t.Fatalf("Parent(%d) = %d, want %d", childPID, ppid, os.Getpid())
	}

	_ = stdin.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("child wait: %v", err)
	}
	if got, err := Parent(childPID); err == nil {
		t.Fatalf("Parent(exited %d) = %d, want error", childPID, got)
	}
	if got, err := Parent(0); err == nil {
		t.Fatalf("Parent(0) = %d, want error", got)
	}
}
