package sandboxinit

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestApplySelfOOMScoreAdjAndDegrade(t *testing.T) {
	if runtime.GOOS != "linux" {
		if err := ApplySelfOOMScoreAdj(0); err != nil {
			t.Fatalf("non-linux ApplySelfOOMScoreAdj(0) = %v, want nil", err)
		}
		if err := ApplySelfOOMScoreAdj(500); err != ErrOOMUnsupported {
			t.Fatalf("non-linux ApplySelfOOMScoreAdj(500) = %v, want ErrOOMUnsupported", err)
		}
		return
	}

	// 1. Raises a lower score to target.
	dir := t.TempDir()
	fake := filepath.Join(dir, "oom_score_adj")
	if err := os.WriteFile(fake, []byte("0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := procSelfOOMScoreAdj
	procSelfOOMScoreAdj = fake
	t.Cleanup(func() { procSelfOOMScoreAdj = old })

	if err := ApplySelfOOMScoreAdj(500); err != nil {
		t.Fatalf("raise 0->500: %v", err)
	}
	got, err := os.ReadFile(fake)
	if err != nil || strings.TrimSpace(string(got)) != "500" {
		t.Fatalf("file = %q (%v), want 500", string(got), err)
	}

	// 2. Does not lower an already higher score (avoids unnecessary EACCES in unprivileged containers).
	if err := os.WriteFile(fake, []byte("700\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := ApplySelfOOMScoreAdj(500); err != nil {
		t.Fatalf("already higher 700>=500 should skip write, got err: %v", err)
	}

	// 3. Returns error cleanly on unwritable/missing procfs file so caller logs and degrades safely.
	procSelfOOMScoreAdj = filepath.Join(dir, "nonexistent", "oom_score_adj")
	if err := ApplySelfOOMScoreAdj(500); err == nil {
		t.Fatal("expected error for missing procfs path")
	}
}
