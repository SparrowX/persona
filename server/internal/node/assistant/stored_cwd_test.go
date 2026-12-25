package assistant

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/identity"
)

// A conversation resumed without a folder runs where it ran before; when that folder is gone (the data directory
// moved), in the folder of the same name in the data directory, else the assistant directory (#6299).
func TestStoredCwd(t *testing.T) {
	t.Setenv("PERSONA_HOME", "")
	home := t.TempDir()
	data := identity.DataDir(home)
	for _, d := range []string{"assistant", "health"} {
		if err := os.MkdirAll(filepath.Join(data, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	gone := filepath.Join(t.TempDir(), ".previous")
	kept := t.TempDir()
	dirExists := func(p string) bool {
		st, err := os.Stat(p)
		return err == nil && st.IsDir()
	}
	unlisted := func(string) bool { return false }
	fallback := func() string { return identity.AssistantDir(home) }
	cases := []struct{ name, stored, want string }{
		{"a stored folder that exists", kept, kept},
		{"the assistant directory moved", filepath.Join(gone, "assistant"), filepath.Join(data, "assistant")},
		{"the health space moved", filepath.Join(gone, "health"), filepath.Join(data, "health")},
		{"gone with nothing of its name", filepath.Join(gone, "elsewhere"), identity.AssistantDir(home)},
		{"none stored", "", identity.AssistantDir(home)},
	}
	for _, c := range cases {
		if got := StoredCwd(c.stored, home, dirExists, unlisted, fallback); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	if _, err := os.Stat(gone); !os.IsNotExist(err) {
		t.Errorf("the gone folder was made again: %v", err)
	}
}
