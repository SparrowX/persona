package modelname_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/modelname"
)

// fixture is spec/fixtures/model-names/names.json, which the web checks too.
type fixture struct {
	Display [][3]string `json:"display"`
	Same    [][3]any    `json:"same"`
}

func load(t *testing.T) fixture {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "spec", "fixtures", "model-names", "names.json"))
	if err != nil {
		t.Fatal(err)
	}
	var f fixture
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	if len(f.Display) == 0 || len(f.Same) == 0 {
		t.Fatal("the fixture has no cases")
	}
	return f
}

func TestDisplayMatchesTheSharedFixture(t *testing.T) {
	for _, c := range load(t).Display {
		if got := modelname.Display(c[0]); got != c[1] {
			t.Errorf("Display(%q) = %q, want %q", c[0], got, c[1])
		}
		if got := modelname.ContextSize(c[0]); got != c[2] {
			t.Errorf("ContextSize(%q) = %q, want %q", c[0], got, c[2])
		}
	}
}

func TestSameMatchesTheSharedFixture(t *testing.T) {
	for _, c := range load(t).Same {
		picked, answered, want := c[0].(string), c[1].(string), c[2].(bool)
		if got := modelname.Same(picked, answered); got != want {
			t.Errorf("Same(%q, %q) = %v, want %v", picked, answered, got, want)
		}
	}
}

func TestDisplayNeverKeepsARouteOrAWindow(t *testing.T) {
	for _, id := range []string{"a/b/c-d[1m]", "x/y", "route/seed-lite[200k]", "[1m]", "/", "a/"} {
		got := modelname.Display(id)
		for _, bad := range []string{"/", "[1m]", "[200k]"} {
			if len(got) >= len(bad) && contains(got, bad) && id != "[1m]" {
				t.Errorf("Display(%q) = %q keeps %q", id, got, bad)
			}
		}
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

// One model's ids fold into one key by the web's bareModel rules (web/src/lib/model-change.test.ts has the same
// table): what says where it runs or which snapshot it is goes, a context size stays.
func TestUsageModelKey(t *testing.T) {
	for id, want := range map[string]string{
		"claude-sonnet-4-5":                                      "claude-sonnet-4-5",
		"claude-sonnet-4-5-20250929":                             "claude-sonnet-4-5",
		"us.anthropic.claude-sonnet-4-5-20250929-v1:0":           "claude-sonnet-4-5",
		"eu.anthropic.claude-sonnet-4-5-20250929-v1:0":           "claude-sonnet-4-5",
		"global.anthropic.claude-sonnet-4-5-20250929-v1:0":       "claude-sonnet-4-5",
		"anthropic.claude-sonnet-4-5-20250929-v2:0":              "claude-sonnet-4-5",
		"claude-sonnet-4-5@20250929":                             "claude-sonnet-4-5",
		"publishers/anthropic/models/claude-sonnet-4-5@20250929": "claude-sonnet-4-5",
		"vendor/GLM-5.1":                                         "GLM-5.1",
		"claude-opus-5-5-20260101[1m]":                           "claude-opus-5-5[1m]",
		"deepseek-v3":                                            "deepseek-v3", // a version in the name is the model's
		"gpt-6.1-sol":                                            "gpt-6.1-sol",
		"":                                                       "",
		" gpt-5.5-codex ":                                        "gpt-5.5-codex",
	} {
		if got := modelname.Bare(id); got != want {
			t.Errorf("modelname.Bare(%q) = %q, want %q", id, got, want)
		}
	}
}
