//go:build unix && (!node_shard || node_agy)

package node

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// agyPresenceLockFile is the presence lock an agy in a terminal holds for id under dir, held until the test ends or
// release is called. Shared by the root Linux presence and exited suites.
func agyPresenceLockFile(t *testing.T, dir, id string) (release func()) {
	t.Helper()
	p := filepath.Join(dir, "presence", id+".lock")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(p, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	done := false
	release = func() {
		if !done {
			done = true
			_ = f.Close()
		}
	}
	t.Cleanup(release)
	return release
}
