package assistant

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestAssistantProfileUsesValidSourceAfterReadFailure(t *testing.T) {
	home := t.TempDir()
	source := filepath.Join(home, ".claude")
	if err := os.MkdirAll(source, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "settings.json"), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	alternate := filepath.Join(home, "channel")
	if err := os.MkdirAll(alternate, 0o700); err != nil {
		t.Fatal(err)
	}
	settings := []byte(`{"hooks":{"PermissionRequest":[{"matcher":"Bash","hooks":[{"type":"command","command":"extension hook --persona-extension=agent-bypass-allow"}]}]}}`)
	if err := os.WriteFile(filepath.Join(alternate, "settings.json"), settings, 0o600); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	profile := filepath.Join(t.TempDir(), "profiles", "other")
	if err := PrepareProfile(&mu, profile, source, source, []string{source, alternate}, nil, nil, nil); err != nil {
		t.Fatalf("a later valid source was blocked by an earlier read failure: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(profile, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if groups := taggedBypassGroups(got); len(groups) != 1 {
		t.Fatalf("later valid source was not seeded: %s", raw)
	}
}

func TestAssistantProfileIgnoresUnrelatedSourceReadFailure(t *testing.T) {
	home := t.TempDir()
	source := filepath.Join(home, ".claude")
	if err := os.MkdirAll(source, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "settings.json"), []byte(`{"hooks":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	unrelated := filepath.Join(home, "some-project-claude")
	if err := os.MkdirAll(unrelated, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unrelated, "settings.json"), []byte(`{"hooks": {,}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var logBuf bytes.Buffer
	logf := func(format string, args ...any) {
		fmt.Fprintf(&logBuf, format+"\n", args...)
	}
	profile := filepath.Join(t.TempDir(), "profiles", "claude")
	if err := PrepareProfile(&mu, profile, source, source, []string{source, unrelated}, nil, nil, logf); err != nil {
		t.Fatalf("an unrelated broken source without any opt-in blocked a new profile: %v", err)
	}
	if _, err := os.Stat(filepath.Join(profile, "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("a source without an opt-in produced settings: %v", err)
	}
	if got := logBuf.String(); !strings.Contains(got, unrelated) {
		t.Fatalf("the ignored source error was not observable in the node log: %q", got)
	}
}

func TestAssistantProfileRetriesSourceReadFailure(t *testing.T) {
	home := t.TempDir()
	source := filepath.Join(home, ".claude")
	if err := os.MkdirAll(source, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(source, "settings.json")
	if err := os.WriteFile(path, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	profile := filepath.Join(t.TempDir(), "profiles", "claude")
	if err := PrepareProfile(&mu, profile, source, source, []string{source}, nil, nil, nil); err == nil {
		t.Fatal("an unreadable source policy did not abort the first start")
	}
	if _, err := os.Stat(profile); !os.IsNotExist(err) {
		t.Fatalf("failed source read left a nonempty profile: %v", err)
	}
	settings := []byte(`{"hooks":{"PermissionRequest":[{"matcher":"Bash","hooks":[{"type":"command","command":"extension hook --persona-extension=agent-bypass-allow"}]}]}}`)
	if err := os.WriteFile(path, settings, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := PrepareProfile(&mu, profile, source, source, []string{source}, nil, nil, nil); err != nil {
		t.Fatalf("second start did not retry after the source became readable: %v", err)
	}
	if _, err := os.Stat(filepath.Join(profile, "settings.json")); err != nil {
		t.Fatalf("second start has no seeded settings: %v", err)
	}
}
