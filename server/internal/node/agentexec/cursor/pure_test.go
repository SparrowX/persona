package cursor

import (
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestNormalizeCursorACPMode(t *testing.T) {
	cases := map[string]string{
		"":                  proto.ModeDefault,
		"default":           proto.ModeDefault,
		"plan":              proto.ModePlan,
		"acceptEdits":       "acceptEdits",
		"accept-edits":      "acceptEdits",
		"bypassPermissions": proto.ModeBypass,
		"bypass":            proto.ModeBypass,
		"unknown":           "unknown",
	}
	for in, want := range cases {
		if got := normalizeCursorACPMode(in); got != want {
			t.Errorf("normalizeCursorACPMode(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCursorACPUUIDFromID(t *testing.T) {
	if id, ok := cursorACPUUIDFromID("cursor-cli-12345678-1234-1234-1234-1234567890ab"); !ok || id != "12345678-1234-1234-1234-1234567890ab" {
		t.Fatalf("uuid = %q,%v", id, ok)
	}
	if _, ok := cursorACPUUIDFromID("cursor-cli-not-a-uuid"); ok {
		t.Fatal("expected non-uuid id to be rejected")
	}
	if _, ok := cursorACPUUIDFromID("other-12345678-1234-1234-1234-1234567890ab"); ok {
		t.Fatal("expected non-cursor id to be rejected")
	}
}

func TestPathStrictlyWithinDir(t *testing.T) {
	if !pathStrictlyWithinDir("/work/project/file.txt", "/work/project") {
		t.Error("expected file within dir")
	}
	if pathStrictlyWithinDir("/work/other/file.txt", "/work/project") {
		t.Error("expected sibling path outside dir")
	}
	if pathStrictlyWithinDir("/work/project/../secret", "/work/project") {
		t.Error("expected traversal path rejected")
	}
	if pathStrictlyWithinDir("", "/work/project") {
		t.Error("expected empty target rejected")
	}
}

func TestResolveCursorACPPath(t *testing.T) {
	got := resolveCursorACPPath("sub/../file.txt", "/work/project", "/home/u")
	if want := "/work/project/file.txt"; got != want {
		t.Fatalf("resolved = %q, want %q", got, want)
	}
	if got := resolveCursorACPPath("/etc/passwd", "/work/project", "/home/u"); got != "/etc/passwd" {
		t.Fatalf("absolute path = %q", got)
	}
	if got := resolveCursorACPPath("rel.txt", "", "/home/u"); got != "" {
		t.Fatalf("relative with empty cwd = %q, want empty", got)
	}
}

func TestACPPermissionSelectedShape(t *testing.T) {
	obj := acpPermissionSelected("opt-allow-once")
	if obj["outcome"] == nil {
		t.Fatalf("expected outcome payload, got %v", obj)
	}
}

// Recent stored rows read as idle, older ones offline.
func TestCursorRowIdleWhenRecent(t *testing.T) {
	const conv = "d347d7ba-2fc0-455e-b4b4-cc1af2b96f96"
	now := time.Now()
	if r := cursorRowAt(cursorChat{ID: cursorIDPrefix + conv, Modified: now.Add(-71 * time.Hour)}, now); r.Status != proto.StatusIdle {
		t.Fatalf("71 hours: %s", r.Status)
	}
	if r := cursorRowAt(cursorChat{ID: cursorIDPrefix + conv, Modified: now.Add(-73 * time.Hour)}, now); r.Status != proto.StatusOffline {
		t.Fatalf("73 hours: %s", r.Status)
	}
}

func TestCursorStreamID(t *testing.T) {
	for msg, want := range map[string]string{
		"stream error: stream ID 429; INTERNAL_ERROR": proto.TurnErrorTransient,
		"stream_id=403; HTTP 429":                     proto.TurnErrorUsageLimit,
	} {
		if _, got, _, _ := classifyCursorACPTurnError(errors.New(msg)); got != want {
			t.Errorf("%q: %s, want %s", msg, got, want)
		}
	}
}
