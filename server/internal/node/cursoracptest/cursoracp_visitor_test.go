//go:build !windows

package cursoracptest_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
	"github.com/nwverse/persona/server/internal/proto"
)

// Cursor runs the owner's conversations alone. A visitor's is refused with the reason, whatever its launcher is called and
// whatever runtime it names: Cursor is not asked for anything, and nothing is kept. The owner's same start goes on.
func TestCursorRunsNoVisitorsConversation(t *testing.T) {
	const uuid, id = "c0ffee11-2222-4333-8444-5555555555aa", "01a20000-0000-7000-8000-0000000000d1"
	home := shortTempDir(t, "ca-vis-")
	trace := filepath.Join(home, "trace.jsonl")
	useFakeCursorAssistant(t, filepath.Join(home, ".cursor"), uuid, trace, "", "", false)
	work := filepath.Join(home, "work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	h := startStandaloneCursorNode(t, standaloneOpts{home: home})
	h.mustCall("launchers.catalog", map[string]any{"launchers": []proto.ManagedLauncher{{Name: "my-cursor", Agent: "cursor", Kind: "launcher"}}}, nil)
	for _, c := range []struct {
		name, method, launcher, runtime, code string
	}{
		{"a conversation", "assistant.send", "cursor", "", "visitor_unsupported"},
		{"a conversation on a registered launcher", "assistant.send", "my-cursor", "", "visitor_unsupported"},
		{"a conversation that names a runtime", "assistant.send", "cursor", cursor.ECursorACPRuntimeID, "visitor_session_mismatch"},
		{"an Agent", "session.start", "cursor", "", "visitor_unsupported"},
	} {
		p := map[string]any{"launcher": c.launcher, "visitor": true, "text": "How is the project?", "new_session_id": id, "origin": "channel", "origin_known": true}
		if c.method == "session.start" {
			p = map[string]any{"launcher": c.launcher, "visitor": true, "prompt": "Look at the project", "session_id": id, "cwd": work}
		}
		if c.runtime != "" {
			p["visitor_runtime"] = c.runtime
		}
		for range 2 {
			if raw, err := h.callRaw(c.method, p); rpcCodeOf(err) != c.code {
				t.Errorf("%s: answered %.120s, %v", c.name, raw, err)
			}
		}
	}
	if asked := readTrace(t, trace); len(asked) > 0 {
		t.Errorf("Cursor was asked: %v", asked)
	}
	for _, n := range h.snapshotNotifies() {
		if n.Method == "state.put" {
			t.Errorf("kept %s", n.Params)
		}
	}
	for _, launcher := range []string{"cursor", "my-cursor"} {
		var res struct {
			SessionID string `json:"session_id"`
		}
		h.mustCall("assistant.send", map[string]any{"launcher": launcher, "text": "How is the project?"}, &res)
		if !strings.HasPrefix(res.SessionID, cursor.IDPrefix) {
			t.Errorf("the owner's on %s is %q", launcher, res.SessionID)
		}
	}
	waitTrace(t, trace, "session/prompt", 2)
}
