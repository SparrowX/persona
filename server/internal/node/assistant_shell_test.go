//go:build !node_shard || node_assistant

package node

import (
	"runtime"
	"testing"
)

func TestInteractiveShellIsTheLoginShell(t *testing.T) {
	sh, err := interactiveShell()
	if runtime.GOOS == "windows" {
		if err != nil || windowsShellName(sh) != "pwsh" {
			t.Fatalf("%s %v", sh, err)
		}
		return
	}
	if err != nil || sh != loginShellProgram() {
		t.Fatalf("%s %v", sh, err)
	}
}
