//go:build !node_shard || node_t3codebridge

package node

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// New Agent on a computer whose engine is T3 Code, through the node: the session that waits for its first message shows
// the agent, model, effort and mode its thread will start with (it showed Codex whatever was picked), and the first
// message starts the thread with that effort and mode, after which the row shows the thread as T3 Code lists it, with
// the effort Persona started it with.
func TestT3CodeWaitingSessionShowsWhatItWillStartWith(t *testing.T) {
	f := newFakeT3Code(t)
	useFakeT3Code(t, f)
	f.startID = "thr-new"
	n, _ := runtimeNode(t)
	if _, err := nodeCall(t, n, "engine.use", map[string]any{"engine": proto.EngineT3Code}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.runtimeHost.setT3CodeBridge(false) })
	waitFor(t, "T3 Code threads listed", func() bool { return listed(t, n)["t3code-thr-1"].SessionID != "" })

	start := func(params map[string]any) proto.Session {
		t.Helper()
		raw, err := nodeCall(t, n, "session.start", params)
		if err != nil {
			t.Fatalf("start %v: %v", params, err)
		}
		var started struct {
			Session proto.Session `json:"session"`
		}
		_ = json.Unmarshal(raw, &started)
		return started.Session
	}
	shows := func(what string, s proto.Session, agent, model, effort, mode string) {
		t.Helper()
		if s.Agent != agent || s.Model != model || s.Effort != effort || s.PermissionMode != mode {
			t.Errorf("%s: agent %q model %q effort %q mode %q, want %q %q %q %q", what, s.Agent, s.Model, s.Effort,
				s.PermissionMode, agent, model, effort, mode)
		}
	}

	s := start(map[string]any{"cwd": "/code/demo/src", "launcher": "claude", "effort": "xhigh", "permission_mode": proto.ModeDefault})
	sid := s.SessionID
	shows("the start's answer", s, "claude", "claude-sonnet", "xhigh", proto.ModeDefault)
	waitFor(t, "the waiting session listed", func() bool { return listed(t, n)[sid].SessionID == sid })
	shows("the waiting session's row", listed(t, n)[sid], "claude", "claude-sonnet", "xhigh", proto.ModeDefault)

	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": sid, "text": "Hello T3", "client_msg_id": "first-1"}); err != nil {
		t.Fatalf("the first message: %v", err)
	}
	f.mu.Lock()
	launches := slices.Clone(f.launches)
	f.threads = append(t3codeFakeThreads(), map[string]any{"threadId": t3codeFakeLaunched, "projectId": "proj-1", "title": "Hello T3",
		"status": "running", "providerInstanceId": "claudeAgent", "model": "claude-sonnet", "runtimeMode": "approval-required",
		"interactionMode": "default", "itemCount": 1, "updatedAt": "2026-11-20T11:00:00.000Z"})
	f.mu.Unlock()
	if want := []string{"mcp claudeAgent/claude-sonnet effort=xhigh approval-required/default"}; !slices.Equal(launches, want) {
		t.Fatalf("launches = %q, want %q", launches, want)
	}
	waitFor(t, "the thread under the waiting session's id", func() bool { return listed(t, n)[sid].Title == "Hello T3" })
	shows("the started thread's row", listed(t, n)[sid], "claude", "claude-sonnet", "xhigh", proto.ModeDefault)

	// Codex with an effort and no mode: the waiting row says Codex, and `t3 thread start` takes the effort.
	s = start(map[string]any{"cwd": "/code/demo", "launcher": "codex", "effort": "high"})
	shows("a Codex start's answer", s, "codex", "gpt-5", "high", "")
	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": s.SessionID, "text": "Hi codex", "client_msg_id": "first-2"}); err != nil {
		t.Fatalf("the first message: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.launches) != 2 || f.launches[1] != "cli codex/gpt-5 reasoningEffort=high full-access/default" {
		t.Errorf("launches = %q", f.launches)
	}
}

// Through the node, as the iOS app's New Agent starts (Claude launcher, no effort, no first message): the waiting
// session shows the effort of T3 Code's default for all projects, and its first message starts the thread with it.
func TestT3CodeWaitingSessionShowsTheDefaultsEffort(t *testing.T) {
	f := newFakeT3Code(t)
	useFakeT3Code(t, f)
	f.setAllProjectsDefault(t, map[string]any{"instanceId": "claudeAgent", "model": "claude-sonnet",
		"options": []map[string]any{{"id": "effort", "value": "xhigh"}}})
	n, _ := runtimeNode(t)
	if _, err := nodeCall(t, n, "engine.use", map[string]any{"engine": proto.EngineT3Code}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.runtimeHost.setT3CodeBridge(false) })
	waitFor(t, "T3 Code threads listed", func() bool { return listed(t, n)["t3code-thr-1"].SessionID != "" })

	raw, err := nodeCall(t, n, "session.start", map[string]any{"cwd": "/code/demo/src", "launcher": "claude"})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	var started struct {
		Session proto.Session `json:"session"`
	}
	_ = json.Unmarshal(raw, &started)
	s := started.Session
	if s.Agent != "claude" || s.Model != "claude-sonnet" || s.Effort != "xhigh" {
		t.Errorf("the waiting session: agent %q model %q effort %q, want claude claude-sonnet xhigh", s.Agent, s.Model, s.Effort)
	}
	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": s.SessionID, "text": "Hello T3", "client_msg_id": "first-1"}); err != nil {
		t.Fatalf("the first message: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if want := []string{"cli claudeAgent/claude-sonnet effort=xhigh full-access/default"}; !slices.Equal(f.launches, want) {
		t.Errorf("launches = %q, want %q", f.launches, want)
	}
}
