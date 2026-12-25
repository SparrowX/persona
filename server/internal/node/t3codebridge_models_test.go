//go:build !node_shard || node_t3codebridge

package node

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// The apps' New Agent on a computer whose engine is T3 Code, in a project with no default model (as one made with
// `t3 project` or the MCP tools is): the first message starts the thread with the provider of the launcher picked and
// a model T3 Code offers, where it used to fail with T3 Code's "Pass modelSelection: the project has no default model".
func TestT3CodeFirstMessageStartsWithAModelWhenTheProjectHasNone(t *testing.T) {
	f := newFakeT3Code(t)
	n := startT3CodeNode(t, f)

	first := func(start map[string]any, text string) string {
		t.Helper()
		raw, err := nodeCall(t, n, "session.start", start)
		if err != nil {
			t.Fatalf("start %v: %v", start, err)
		}
		var started struct {
			Session proto.Session `json:"session"`
		}
		_ = json.Unmarshal(raw, &started)
		sid := started.Session.SessionID
		if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": sid, "text": text, "client_msg_id": text}); err != nil {
			t.Fatalf("the first message after start %v: %v", start, err)
		}
		return sid
	}
	// Codex picked, no model: Codex's first model.
	sid := first(map[string]any{"cwd": "/code/demo/src", "launcher": "codex"}, "hello 测试")
	waitFor(t, "the thread's provider and model on its session", func() bool {
		s := listed(t, n)[sid]
		return s.Agent == "codex" && s.Model == "gpt-5"
	})
	// Claude and one of its models picked.
	first(map[string]any{"cwd": "/code/demo", "launcher": "claude", "model": "claude-opus"}, "hi claude")
	// A launcher whose name says nothing, of the kind the hub said (agent_type, passed on by the node).
	first(map[string]any{"cwd": "/code/demo", "launcher": "work", "agent_type": "codex"}, "hi work")

	f.mu.Lock()
	defer f.mu.Unlock()
	want := []string{"proj-1 codex/gpt-5", "proj-1 claudeAgent/claude-opus", "proj-1 codex/gpt-5"}
	if !slices.Equal(f.startModels, want) {
		t.Errorf("started with %q, want %q", f.startModels, want)
	}
	if wantStarts := []string{"proj-1 hello 测试", "proj-1 hi claude", "proj-1 hi work"}; !slices.Equal(f.starts, wantStarts) {
		t.Errorf("starts = %q, want %q", f.starts, wantStarts)
	}
}

// A thread seen in Persona is visited in T3 Code (node/agentexec/t3code/visit): the bridge says it keeps a read mark
// (caps.seen), so the node tells it, and it sends the visit with a session of its own, revoked when the bridge stops.
func TestT3CodeThreadSeenInPersonaIsVisitedInT3Code(t *testing.T) {
	f := newFakeT3Code(t)
	f.threads = []map[string]any{{"threadId": "thr-1", "projectId": "proj-1", "title": "A thread", "status": "completed", "itemCount": 4},
		{"threadId": "thr-gone", "projectId": "proj-1", "title": "Deleted in T3 Code since", "status": "completed", "itemCount": 4}}
	n := startT3CodeNode(t, f)
	if _, err := nodeCall(t, n, "session.seen", map[string]any{"session_id": "t3code-thr-1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := nodeCall(t, n, "session.seen", map[string]any{"session_id": "t3code-thr-gone"}); err == nil {
		t.Fatal("a visit T3 Code refused (the thread is gone there) was answered as done") // the manager logs the error
	}
	if got := f.seen.Threads(); !slices.Equal(got, []string{"thr-1"}) || f.seen.Live() != 1 {
		t.Fatalf("visited in T3 Code: %q with %d sessions, want thr-1 with one", got, f.seen.Live())
	}
	n.runtimeHost.setT3CodeBridge(false)
	if f.seen.Live() != 0 {
		t.Fatal("the session the visit was sent with was not revoked when the bridge stopped")
	}
}
