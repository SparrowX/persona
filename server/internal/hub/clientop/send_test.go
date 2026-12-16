package clientop

import (
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestKeepableConflictAndLauncher(t *testing.T) {
	for _, code := range []string{
		assistantwire.CodeConversationBusy,
		assistantwire.CodeConversationCompacting,
		proto.CodeAgyNotLoggedIn,
		"auth_required", // Older Antigravity nodes still send this code.
	} {
		if !KeepableConflictCode(http.StatusConflict, code) {
			t.Fatalf("KeepableConflictCode(409, %q) = false, want true", code)
		}
		if KeepableConflictCode(http.StatusBadRequest, code) {
			t.Fatalf("KeepableConflictCode(400, %q) = true, want false", code)
		}
	}
	if KeepableConflictCode(http.StatusConflict, "not_found") {
		t.Fatal("KeepableConflictCode(409, not_found) = true, want false")
	}
	if got := KeepLauncher([]byte(`{"code":"agy_not_logged_in","launcher":"agy@work"}`), map[string]any{"launcher": "agy"}); got != "agy@work" {
		t.Fatalf("KeepLauncher error-body precedence = %q, want agy@work", got)
	}
	if got := KeepLauncher([]byte(`{"code":"agy_not_logged_in"}`), map[string]any{"launcher": "agy"}); got != "agy" {
		t.Fatalf("KeepLauncher message fallback = %q, want agy", got)
	}
	if got := KeepLauncher(nil, nil); got != "" {
		t.Fatalf("KeepLauncher empty = %q, want empty", got)
	}
	blocker, tasks, count := ParseBackgroundTasksBlocker([]byte(`{"reason":"background_tasks","background_tasks":[{"id":"t1","description":"build"}],"background_tasks_count":2}`))
	if blocker != proto.UndeliveredBlockerBackgroundTasks || len(tasks) != 1 || count != 2 {
		t.Fatalf("ParseBackgroundTasksBlocker = (%q, %d, %d), want (background_tasks, 1, 2)", blocker, len(tasks), count)
	}
}

func TestSendWait(t *testing.T) {
	if switchSendWait < 8*time.Minute {
		t.Errorf("the hub waits %v, less than the node's checks (1 min), handoff and switch to the other engine (5½ min) with a margin", switchSendWait)
	}
	for _, tc := range []struct {
		p    map[string]any
		s    proto.Session
		want time.Duration
	}{
		{map[string]any{"text": "hi"}, proto.Session{Status: proto.StatusIdle}, 90 * time.Second},
		{map[string]any{"text": "hi"}, proto.Session{Status: proto.StatusOffline}, 5 * time.Minute},
		{map[string]any{"text": "continue"}, proto.Session{Agent: "claude", Status: proto.StatusIdle, PaneID: "p1"}, proto.LauncherRefreshSendWait},
		{map[string]any{"text": "continue"}, proto.Session{Agent: "codex", Status: proto.StatusIdle, PaneID: "p1"}, 90 * time.Second},
		// a switch picked a moment ago, not on the cached row yet: the request says so
		{map[string]any{"text": "hi", "apply_switch": true}, proto.Session{Status: proto.StatusIdle}, switchSendWait},
	} {
		if got := SendWait(tc.p, tc.s); got != tc.want {
			t.Errorf("SendWait(%v, %s) = %v, want %v", tc.p, tc.s.Status, got, tc.want)
		}
	}
}
