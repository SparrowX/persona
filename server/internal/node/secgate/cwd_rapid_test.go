package secgate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/readonlycmd"
	"pgregory.net/rapid"
)

func TestRapidReadPathsSubtreeAlignment(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "sub")
	out := t.TempDir()
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sub, filepath.Join(root, "link-in")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(out, filepath.Join(root, "link-out")); err != nil {
		t.Fatal(err)
	}
	raw := func(cmd string) json.RawMessage {
		b, _ := json.Marshal(map[string]string{"command": cmd})
		return b
	}
	rapid.Check(t, func(rt *rapid.T) {
		execCwd := rapid.SampledFrom([]string{root, sub, filepath.Join(root, "link-in"), out, filepath.Join(root, "link-out")}).Draw(rt, "execCwd")
		command := rapid.SampledFrom([]string{"git log", "ls", "git status", "pwd"}).Draw(rt, "command")
		_, read, externalRead := ReadPathsWithDispatch("Bash", raw(command), execCwd, root, true, nil)
		if !readonlycmd.WithinPhysicalRoot(execCwd, root) {
			if read || externalRead {
				rt.Fatalf("escaped cwd %q produced read proof for %q", execCwd, command)
			}
			return
		}
		if !read {
			rt.Fatalf("ordinary read %q at in-root cwd %q not proven", command, execCwd)
		}
	})
}
