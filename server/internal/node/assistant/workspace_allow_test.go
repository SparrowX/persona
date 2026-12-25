package assistant

import (
	"os"
	"path/filepath"
	"testing"
)

// linkedStateDir makes <root>/.persona-state/assistant and the link <root>/.persona -> .persona-state, as on a computer whose state
// directory was renamed: the node starts the assistant in .persona/assistant, Claude Code names the files it writes by
// the path it resolved (.persona-state/assistant/...). It returns both spellings of the assistant's directory.
func linkedStateDir(t *testing.T) (configured, real string) {
	t.Helper()
	root := t.TempDir()
	real = filepath.Join(root, ".persona-state", "assistant")
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".persona-state", filepath.Join(root, ".persona")); err != nil {
		t.Skipf("symlink: %v", err)
	}
	return filepath.Join(root, ".persona", "assistant"), real
}

func TestInWorkspaceResolvesLinks(t *testing.T) {
	configured, real := linkedStateDir(t)
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(real, "out")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		path string
		want bool
	}{
		{filepath.Join(real, "designs", "a.md"), true},       // the resolved spelling, a directory not made yet
		{filepath.Join(configured, "designs", "a.md"), true}, // the configured spelling, through the link
		{filepath.Join(real, "notes.md"), true},
		{filepath.Join(real, ".claude", "settings.local.json"), false}, // its own agent's settings still ask
		{filepath.Join(configured, ".git", "config"), false},
		{filepath.Join(real, "out", "x.md"), false},       // a link inside that leads out
		{filepath.Join(real+"-other", "x.md"), false},     // a sibling sharing the prefix
		{filepath.Join(real, "..", "health", "x"), false}, // out through ..
		{real, false},
		{filepath.Join(outside, "x.md"), false},
		{"designs/a.md", false},
	} {
		for _, dir := range []string{configured, real} {
			if got := InWorkspace(c.path, dir); got != c.want {
				t.Errorf("InWorkspace(%s, %s) = %v, want %v", c.path, dir, got, c.want)
			}
		}
	}
}

// A health conversation's reports rule names the directory both ways: Claude Code names the file by the resolved one.
func TestHealthReportRulesBothSpellings(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".persona-state", "health"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".persona-state", filepath.Join(root, ".persona")); err != nil {
		t.Skipf("symlink: %v", err)
	}
	t.Setenv("HOME", root)
	health := filepath.Join(root, ".persona", "health")
	rules := HealthReportRules(health)
	want := []string{"Edit(/" + filepath.Join(health, "reports") + "/**)", "Edit(/" + filepath.Join(realPath(health), "reports") + "/**)"}
	if len(rules) != 2 || rules[0] != want[0] || rules[1] != want[1] {
		t.Fatalf("rules %q, want %q", rules, want)
	}
}
