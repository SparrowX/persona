package claude

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestManagedSettingsFilesAcrossPlatforms(t *testing.T) {
	gotNoWin := ManagedSettingsFiles([]string{"/Library/Application Support/ClaudeCode/managed-settings.json"}, "")
	wantNoWin := []string{
		"/etc/claude-code/managed-settings.json",
		"/Library/Application Support/ClaudeCode/managed-settings.json",
	}
	if !slices.Equal(gotNoWin, wantNoWin) {
		t.Fatalf("without ProgramFiles: got %v, want %v", gotNoWin, wantNoWin)
	}

	gotWin := ManagedSettingsFiles([]string{"/Library/Application Support/ClaudeCode/managed-settings.json"}, `C:\Program Files`)
	wantWin := append(wantNoWin, filepath.Join(`C:\Program Files`, "ClaudeCode", "managed-settings.json"))
	if !slices.Equal(gotWin, wantWin) {
		t.Fatalf("with ProgramFiles: got %v, want %v", gotWin, wantWin)
	}
}
