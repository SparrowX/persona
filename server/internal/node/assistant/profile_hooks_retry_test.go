package assistant

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestAssistantEmptyProfileRetriesFailedSeed(t *testing.T) {
	home := t.TempDir()
	source := filepath.Join(home, ".claude")
	if err := os.MkdirAll(source, 0o700); err != nil {
		t.Fatal(err)
	}
	settings := []byte(`{"hooks":{"PermissionRequest":[{"matcher":"Bash","hooks":[{"type":"command","command":"extension hook --persona-extension=agent-bypass-allow"}]}]}}`)
	if err := os.WriteFile(filepath.Join(source, "settings.json"), settings, 0o600); err != nil {
		t.Fatal(err)
	}
	fail := true
	write := func(path string, body []byte) error {
		if fail {
			return errors.New("synthetic seed write failure")
		}
		return writeFileAtomic(path, body)
	}
	var mu sync.Mutex
	profile := filepath.Join(t.TempDir(), "profiles", "claude")
	if err := PrepareProfile(&mu, profile, source, source, []string{source}, nil, write, nil); err == nil {
		t.Fatal("seed write failure did not abort the first start")
	}
	if _, err := os.Stat(profile); !os.IsNotExist(err) {
		t.Fatalf("failed first start left a nonempty profile behind: %v", err)
	}

	fail = false
	if err := PrepareProfile(&mu, profile, source, source, []string{source}, nil, write, nil); err != nil {
		t.Fatalf("second start did not retry the seed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(profile, "settings.json")); err != nil {
		t.Fatalf("second start has no seeded settings: %v", err)
	}
}
