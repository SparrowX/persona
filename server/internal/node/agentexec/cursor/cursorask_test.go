package cursor

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

func cursorApprovalFixture(t *testing.T) *screen.CursorApproval {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "screen", "testdata", "cursor-2026.12.04-shell-approval.txt"))
	if err != nil {
		t.Fatal(err)
	}
	d := screen.ReadCursorApproval(string(b))
	if d == nil {
		t.Fatal("expected parsed CursorApproval from fixture")
	}
	return d
}

func TestCursorBuildApprovalCardAndAskTracker(t *testing.T) {
	d := cursorApprovalFixture(t)
	const (
		session = "cursor-w1-p1"
		cwd     = "/work/demo"
	)
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	id := ApprovalID(session, d.Rev())
	if !strings.HasPrefix(id, ApprovalPrefix) {
		t.Fatalf("ApprovalID = %q, want prefix %q", id, ApprovalPrefix)
	}
	if again := ApprovalID(session, d.Rev()); again != id {
		t.Fatalf("ApprovalID not deterministic: %q != %q", again, id)
	}

	var tracker AskTracker
	created := tracker.CreatedAt(id, now)
	if !created.Equal(now) {
		t.Fatalf("first CreatedAt = %v, want %v", created, now)
	}
	if again := tracker.CreatedAt(id, now.Add(time.Minute)); !again.Equal(created) {
		t.Fatalf("second CreatedAt = %v, want %v", again, created)
	}
	if seenAt, ok := tracker.Seen(id); !ok || !seenAt.Equal(created) {
		t.Fatalf("Seen = (%v, %v), want (%v, true)", seenAt, ok, created)
	}

	ix := BuildApprovalCard(i18n.En, cursorAgent, session, "Git Status Report", cwd, id, d, "git status", created, now)
	if ix.ID != id || ix.SessionID != session || ix.Kind != proto.IxPermission ||
		ix.ToolName != "Bash" || ix.Summary != "git status" || ix.Reason != "Not in allowlist: git status" ||
		ix.AlwaysLabel == "" || ix.Agent != cursorAgent {
		t.Fatalf("card = %+v", ix)
	}
	var input map[string]string
	if err := json.Unmarshal(ix.ToolInput, &input); err != nil || input["command"] != "git status" {
		t.Fatalf("input = %s (%v)", ix.ToolInput, err)
	}

	// Unrelated hooked command does not override the box's shown command.
	ixMismatch := BuildApprovalCard(i18n.En, cursorAgent, session, "Git Status Report", cwd, id, d, "rm -rf /tmp", created, now)
	if ixMismatch.Summary != "git status" {
		t.Fatalf("mismatched hook command replaced summary: %q", ixMismatch.Summary)
	}

	// Keep drops closed approval IDs.
	tracker.Keep(map[string]bool{})
	if _, ok := tracker.Seen(id); ok {
		t.Fatal("Keep(empty) did not evict closed approval id")
	}
}

func TestCursorResolveApprovalOption(t *testing.T) {
	d := cursorApprovalFixture(t)
	cases := []struct {
		name     string
		allow    bool
		always   bool
		wantRole string
		wantKey  string
	}{
		{"allow once", true, false, screen.CursorAllow, "y"},
		{"always", true, true, screen.CursorAlways, "tab"},
		{"deny", false, false, screen.CursorDecline, "n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			role, key, label, ok := ResolveApprovalOption(d, tc.allow, tc.always)
			if !ok || role != tc.wantRole || key != tc.wantKey || label == "" {
				t.Fatalf("ResolveApprovalOption(allow=%v, always=%v) = (%v, %q, %q, %v), want (%v, %q, non-empty, true)",
					tc.allow, tc.always, role, key, label, ok, tc.wantRole, tc.wantKey)
			}
		})
	}
}
