package termhost

import (
	"runtime"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
)

func TestWindowsPromptShell(t *testing.T) {
	for name, want := range map[string]bool{
		`C:\WINDOWS\System32\WindowsPowerShell\v1.0\powershell.exe`: true, "POWERSHELL.EXE": true, "powershell": true,
		`C:\Users\u\pwsh7\pwsh.exe`: true, "pwsh": true, "C:/Program Files/Git/bin/bash.exe": true, "bash.exe": true, "-bash": true,
		"cmd.exe": false, `C:\WINDOWS\system32\cmd.exe`: false, "PING.EXE": false, "claude.exe": false, "node.exe": false, "": false,
	} {
		if got := IsWindowsPromptShell(name); got != want {
			t.Errorf("windowsPromptShell(%q) = %t, want %t", name, got, want)
		}
	}
}

func TestShellProgramRecognizesWindowsPaths(t *testing.T) {
	for _, name := range []string{
		"C:/Program Files/Git/bin/bash.exe",
		`C:\Program Files\Git\usr\bin\bash.exe`,
		"bash.exe", "BASH.EXE", "-bash", "/bin/sh", "PWSh.EXE",
	} {
		want := runtime.GOOS == "windows" || name == "-bash" || name == "/bin/sh"
		if got := host.ShellProgram(name); got != want {
			t.Errorf("host.ShellProgram(%q) on %s = %t, want %t", name, runtime.GOOS, got, want)
		}
	}
	for _, name := range []string{"powershell.exe", "cmd.exe", "claude.exe", "bash.exe.bak", ""} {
		if host.ShellProgram(name) {
			t.Errorf("%q was unexpectedly recognized as a shell", name)
		}
	}
}
