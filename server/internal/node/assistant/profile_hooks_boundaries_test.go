package assistant

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestAssistantExistingProfileKeepsSettings(t *testing.T) {
	home := t.TempDir()
	source := filepath.Join(home, ".claude")
	if err := os.MkdirAll(source, 0o700); err != nil {
		t.Fatal(err)
	}
	sourceSettings := `{"hooks":{"PermissionRequest":[{"matcher":"Bash","hooks":[{"type":"command","command":"extension hook --persona-extension=agent-bypass-allow"}]}]}}`
	if err := os.WriteFile(filepath.Join(source, "settings.json"), []byte(sourceSettings), 0o600); err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(t.TempDir(), "profiles", "claude")
	if err := os.MkdirAll(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(profile, "settings.json")
	original := []byte("{\n  \"permissions\": {\"ask\": [\"Bash(example:*)\"]},\n  \"custom\": \"keep me\"\n}\n")
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	if err := PrepareProfile(&mu, profile, source, source, []string{source}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(original) {
		t.Fatalf("existing profile was rewritten:\nbefore %s\nafter  %s", original, got)
	}
}

func TestAssistantNewProfileWithoutSourceCreatesNoSettings(t *testing.T) {
	home := t.TempDir()
	source := filepath.Join(home, ".claude")
	profile := filepath.Join(t.TempDir(), "profiles", "claude")
	var mu sync.Mutex
	if err := PrepareProfile(&mu, profile, source, source, []string{source}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(profile, "settings.json")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("a profile without a source hook gained settings: %v", err)
	}
}

func TestTaggedAssistantBypassGroupsIgnoresMalformedSettings(t *testing.T) {
	for _, settings := range []map[string]any{
		{},
		{"hooks": "not an object"},
		{"hooks": map[string]any{"PermissionRequest": "not a list"}},
		{"hooks": map[string]any{"PermissionRequest": []any{nil, "not a group", map[string]any{"hooks": "not a list"}}}},
	} {
		if got := taggedBypassGroups(settings); len(got) != 0 {
			t.Errorf("malformed settings produced hooks: %+v", got)
		}
	}
}
