package nodekit

import (
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// The line `personad launch` prints for a local launcher's missing program codes the start as that launcher's, and
// names the program.
func TestLocalProgramLine(t *testing.T) {
	line := LocalProgramLine("mycc", "~/bin/no such claude", errors.New("stat: no such file or directory"))
	lines := []string{"personad: " + line}
	if program, ok := LocalProgramMissing("mycc", lines); !ok || program != "~/bin/no such claude" {
		t.Fatalf("program %q %v of %q", program, ok, line)
	}
	if got := MissingFrom("mycc", lines, false); got != proto.CodeLauncherMissing {
		t.Fatalf("MissingFrom = %q", got)
	}
	for _, other := range []string{"alt-wrapper", ""} {
		if _, ok := LocalProgramMissing(other, lines); ok {
			t.Fatalf("read as %q's line", other)
		}
	}
}
