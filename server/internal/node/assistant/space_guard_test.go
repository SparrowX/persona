package assistant

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSpaceSystemDenyRules(t *testing.T) {
	home := t.TempDir()
	cwd := filepath.Join(home, ".persona", "tracks", "example-space")
	if err := os.MkdirAll(filepath.Join(cwd, "trips"), 0o700); err != nil {
		t.Fatal(err)
	}
	rules := SpaceSystemDenyRules(filepath.Join(cwd, "trips"))
	for _, name := range []string{"CLAUDE.md", "AGENTS.md"} {
		want := "Edit(/" + filepath.ToSlash(filepath.Join(cwd, name)) + ")"
		if !slices.Contains(rules, want) {
			t.Errorf("missing %s in %q", want, rules)
		}
	}
	wantSpace := "Edit(/" + filepath.ToSlash(filepath.Join(cwd, ".space")) + "/**)"
	if !slices.Contains(rules, wantSpace) {
		t.Errorf("missing %s in %q", wantSpace, rules)
	}
	for _, rule := range rules {
		if filepath.ToSlash(rule) != rule {
			t.Errorf("rule is not slash-normalized: %q", rule)
		}
		if strings.Contains(rule, "/trips") {
			t.Fatalf("ordinary user directories were denied: %q", rules)
		}
	}
	if got := SpaceSystemDenyRules(filepath.Join(home, ".persona", "assistant")); len(got) != 0 {
		t.Fatalf("main assistant directory got Space rules: %q", got)
	}
}

func TestSpaceGuardStopsAtMainAndFollowsSymlink(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".space"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "SPACE.md"), []byte("unrelated ancestor marker\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mainDir := filepath.Join(home, ".persona", "assistant")
	if err := os.MkdirAll(mainDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if rules := SpaceSystemDenyRules(mainDir); len(rules) != 0 {
		t.Fatalf("main assistant climbed into an ancestor .space: %q", rules)
	}

	real := t.TempDir()
	if err := os.MkdirAll(filepath.Join(real, ".space"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(real, "SPACE.md"), []byte("# Custom space\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "space-link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(real)
	if err != nil {
		t.Fatal(err)
	}
	wantLink := "Edit(/" + filepath.ToSlash(filepath.Join(filepath.Clean(link), ".space")) + "/**)"
	wantResolved := "Edit(/" + filepath.ToSlash(filepath.Join(resolved, ".space")) + "/**)"
	rules := SpaceSystemDenyRules(link)
	for _, want := range []string{wantLink, wantResolved} {
		if !slices.Contains(rules, want) {
			t.Fatalf("symlinked Space rules %q miss %s", rules, want)
		}
	}
}
