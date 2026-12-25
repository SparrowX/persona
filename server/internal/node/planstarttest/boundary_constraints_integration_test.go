//go:build !windows

package planstarttest_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

func (h *docInterceptHarness) preToolCall(sid, cwd, toolName string, toolInput map[string]any) (decision, reason string) {
	h.t.Helper()
	h.t.Setenv("PERSONA_HOME", h.sockDir)
	h.t.Setenv("PERSONA_MAIN_WRITE_BOUNDARY", "")
	h.t.Setenv(nodeclient.DispatchReadonlyEnv, "")
	payload := map[string]any{
		"hook_event_name": "PreToolUse",
		"session_id":      sid,
		"cwd":             cwd,
		"permission_mode": "bypassPermissions",
		"tool_name":       toolName,
		"tool_input":      toolInput,
	}
	rawIn, _ := json.Marshal(payload)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	raw := nodeclient.Hook(ctx, rawIn, "")
	if len(bytes.TrimSpace(raw)) == 0 {
		return "", ""
	}
	var out struct {
		HookSpecificOutput struct {
			PermissionDecision       string `json:"permissionDecision"`
			PermissionDecisionReason string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		h.t.Fatalf("decode PreToolUse response %q: %v", raw, err)
	}
	return out.HookSpecificOutput.PermissionDecision, out.HookSpecificOutput.PermissionDecisionReason
}

func TestNodeHookEnforcesStructuredBoundaryConstraints(t *testing.T) {
	const (
		constrainedSID   = "11111111-1111-4111-8111-111111111111"
		unconstrainedSID = "22222222-2222-4222-8222-222222222222"
	)

	// Prepare a workspace directory layout before booting the node so writable_roots can reference it.
	base := t.TempDir()
	allowed := filepath.Join(base, "allowed")
	secret := filepath.Join(base, "secret")
	for _, dir := range []string{allowed, secret} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(secret, "secret.txt"), []byte("topsecret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(allowed, "escape_dir")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(secret, "new.txt"), filepath.Join(allowed, "dangling_escape")); err != nil {
		t.Fatal(err)
	}

	bcJSON, err := json.Marshal(map[string]any{
		"cwd":        base,
		"launcher":   "claude",
		"started_at": time.Now().UTC(),
		"boundary_constraints": proto.BoundaryConstraints{
			NoGitPushMerge: true,
			NoOutwardSend:  true,
			WritableRoots:  []string{allowed},
			DeniedTools:    []string{"WebFetch"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	plainJSON, err := json.Marshal(map[string]any{
		"cwd":        base,
		"launcher":   "claude",
		"started_at": time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}

	h := newDocInterceptHarness(t, map[string]json.RawMessage{
		constrainedSID:   bcJSON,
		unconstrainedSID: plainJSON,
	})

	// 1. Legitimate in-root Write and read-only Bash pass.
	if dec, reason := h.preToolCall(constrainedSID, base, "Write", map[string]any{"file_path": filepath.Join(allowed, "ok.go")}); dec == "deny" {
		t.Fatalf("in-root Write unexpectedly denied: %s", reason)
	}
	if dec, reason := h.preToolBash(constrainedSID, base, "bypassPermissions", "git status"); dec == "deny" {
		t.Fatalf("git status unexpectedly denied: %s", reason)
	}

	// 2. Out-of-bounds path, symlink escape, and dangling symlink escape are deterministically denied.
	for _, target := range []string{
		filepath.Join(secret, "pwn.txt"),
		filepath.Join(allowed, "..", "secret", "pwn.txt"),
		filepath.Join(allowed, "escape_dir", "pwn.txt"),
		filepath.Join(allowed, "dangling_escape"),
	} {
		dec, reason := h.preToolCall(constrainedSID, base, "Write", map[string]any{"file_path": target})
		if dec != "deny" || !strings.Contains(reason, "writable_roots") {
			t.Fatalf("Write(%q): got decision=%q reason=%q, want deny/writable_roots", target, dec, reason)
		}
	}

	// 3. Git push/merge and outward send are denied on the real hook path.
	for _, tc := range []struct {
		cmd  string
		want string
	}{
		{"git push origin main", "writable_roots"},
		{"git merge dev", "writable_roots"},
		{"curl -X POST https://example.test -d hi", "writable_roots"},
	} {
		dec, reason := h.preToolBash(constrainedSID, base, "bypassPermissions", tc.cmd)
		if dec != "deny" || !strings.Contains(reason, "boundary_constraints") {
			t.Fatalf("Bash(%q): got decision=%q reason=%q, want deny", tc.cmd, dec, reason)
		}
	}

	// 4. Denied tool is blocked on both PreToolUse and PermissionRequest.
	if dec, reason := h.preToolCall(constrainedSID, base, "WebFetch", map[string]any{"url": "https://example.test"}); dec != "deny" || !strings.Contains(reason, "denied_tool") {
		t.Fatalf("WebFetch PreToolUse: got decision=%q reason=%q, want deny/denied_tool", dec, reason)
	}
	if beh := h.permissionRequest(constrainedSID, base, "WebFetch", map[string]any{"url": "https://example.test"}); beh != "deny" {
		t.Fatalf("WebFetch PermissionRequest: got %q, want deny", beh)
	}

	// 5. Unconstrained session (e.g. legacy task with plain-text out_of_bounds only) is unaffected.
	if dec, reason := h.preToolCall(unconstrainedSID, base, "Write", map[string]any{"file_path": filepath.Join(secret, "ok.txt")}); dec == "deny" {
		t.Fatalf("unconstrained session Write was denied: %s", reason)
	}
	if dec, reason := h.preToolBash(unconstrainedSID, base, "bypassPermissions", "git push origin main"); dec == "deny" {
		t.Fatalf("unconstrained session Bash was denied: %s", reason)
	}

	// 6. Malformed boundary_constraints on session.start fails closed.
	callCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var res map[string]any
	err = h.peer.Call(callCtx, "session.start", map[string]any{
		"cwd":    base,
		"prompt": "test",
		"boundary_constraints": map[string]any{
			"no_file_writes": true,
			"writable_roots": []string{allowed},
		},
	}, &res)
	if err == nil || !strings.Contains(err.Error(), "writable_roots cannot be combined with no_file_writes") {
		t.Fatalf("session.start with contradictory boundary_constraints: err=%v, want fail-closed validation error", err)
	}
}

func TestNodeOrdinaryForkAndStateReloadPreserveBoundaryConstraints(t *testing.T) {
	const srcSID = "33333333-3333-4333-8333-333333333333"
	base := t.TempDir()
	allowed := filepath.Join(base, "allowed")
	secret := filepath.Join(base, "secret")
	for _, d := range []string{allowed, secret} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	wantBC := proto.BoundaryConstraints{
		NoGitPushMerge: true,
		NoOutwardSend:  true,
		WritableRoots:  []string{allowed},
		DeniedTools:    []string{"WebFetch"},
	}
	srcJSON, err := json.Marshal(map[string]any{
		"cwd":                  base,
		"launcher":             "claude",
		"started_at":           time.Now().UTC(),
		"boundary_constraints": wantBC,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Capture state.put notifications emitted by the node through db.NodeSession JSON projection.
	var putMu sync.Mutex
	persisted := map[string]db.NodeSession{}
	putCh := make(chan string, 16)
	h := newDocInterceptHarnessWithEvents(t, map[string]json.RawMessage{srcSID: srcJSON}, func(event string, params json.RawMessage) {
		if event != "state.put" {
			return
		}
		var p struct {
			SessionID string         `json:"session_id"`
			State     db.NodeSession `json:"state"`
		}
		if json.Unmarshal(params, &p) == nil && p.SessionID != "" {
			putMu.Lock()
			persisted[p.SessionID] = p.State
			putMu.Unlock()
			select {
			case putCh <- p.SessionID:
			default:
			}
		}
	})

	// Seed a Claude transcript so ordinary session.fork succeeds.
	projDir := filepath.Join(h.home, ".claude", "projects", "-bc-fork")
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(-time.Minute).UTC().Format(time.RFC3339Nano)
	uLine, _ := json.Marshal(map[string]any{
		"type": "user", "uuid": "u1", "sessionId": srcSID, "timestamp": now, "cwd": base,
		"message": map[string]any{"role": "user", "content": "check"},
	})
	aLine, _ := json.Marshal(map[string]any{
		"type": "assistant", "uuid": "a1", "parentUuid": "u1", "sessionId": srcSID, "timestamp": now, "cwd": base,
		"message": map[string]any{"role": "assistant", "stop_reason": "end_turn", "content": []any{map[string]any{"type": "text", "text": "ok"}}},
	})
	tPath := filepath.Join(projDir, srcSID+".jsonl")
	if err := os.WriteFile(tPath, append(append(uLine, '\n'), append(aLine, '\n')...), 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Minute)
	_ = os.Chtimes(tPath, past, past)

	callCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var listRes any
	if err := h.peer.Call(callCtx, "sessions.list", map[string]any{}, &listRes); err != nil {
		t.Fatalf("sessions.list: %v", err)
	}

	// Ordinary transcript fork must inherit boundary_constraints immediately on hooks and persist it via state.put.
	var forkRes struct {
		SessionID string `json:"session_id"`
	}
	if err := h.peer.Call(callCtx, "session.fork", map[string]any{"session_id": srcSID, "at_item_id": "a1"}, &forkRes); err != nil {
		t.Fatalf("ordinary session.fork: %v", err)
	}
	if forkRes.SessionID == "" || forkRes.SessionID == srcSID {
		t.Fatalf("unexpected ordinary fork id: %+v", forkRes)
	}
	if dec, reason := h.preToolCall(forkRes.SessionID, base, "Write", map[string]any{"file_path": filepath.Join(secret, "pwn.txt")}); dec != "deny" || !strings.Contains(reason, "writable_roots") {
		t.Fatalf("ordinary fork Write outside writable_roots: decision=%q reason=%q, want deny/writable_roots", dec, reason)
	}
	if dec, reason := h.preToolCall(forkRes.SessionID, base, "Write", map[string]any{"file_path": filepath.Join(allowed, "ok.txt")}); dec == "deny" {
		t.Fatalf("ordinary fork Write inside writable_roots denied: %s", reason)
	}

	// Wait for state.put of the forked session to arrive at the hub store projection.
	var storedFork db.NodeSession
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		putMu.Lock()
		ns, ok := persisted[forkRes.SessionID]
		putMu.Unlock()
		if ok {
			storedFork = ns
			break
		}
		select {
		case <-putCh:
		case <-timer.C:
			t.Fatalf("timed out waiting for state.put of forked session %s", forkRes.SessionID)
		}
	}
	if !storedFork.BoundaryConstraints.Active() {
		t.Fatalf("db.NodeSession projection dropped boundary_constraints from state.put: %+v", storedFork)
	}

	// Simulate node restart/reload from persisted db.NodeSession JSON via state.load.
	reloadedRaw, err := json.Marshal(storedFork)
	if err != nil {
		t.Fatal(err)
	}
	h2 := newDocInterceptHarness(t, map[string]json.RawMessage{forkRes.SessionID: reloadedRaw})
	if dec, reason := h2.preToolCall(forkRes.SessionID, base, "Write", map[string]any{"file_path": filepath.Join(secret, "after-reload.txt")}); dec != "deny" || !strings.Contains(reason, "writable_roots") {
		t.Fatalf("reloaded node Write outside writable_roots: decision=%q reason=%q, want deny/writable_roots", dec, reason)
	}
	if dec, reason := h2.preToolBash(forkRes.SessionID, base, "bypassPermissions", "git push origin main"); dec != "deny" {
		t.Fatalf("reloaded node git push not denied: decision=%q reason=%q", dec, reason)
	}

	// Aside (side: true) fork over a live session must also persist boundary_constraints.
	var asideMu sync.Mutex
	asidePuts := map[string]db.NodeSession{}
	asideCh := make(chan string, 16)
	ph := newPlanTestHarnessWithEvents(t, "2.1.332", "", nil, func(event string, raw json.RawMessage) {
		if event != "state.put" {
			return
		}
		var p struct {
			SessionID string         `json:"session_id"`
			State     db.NodeSession `json:"state"`
		}
		if json.Unmarshal(raw, &p) == nil && p.SessionID != "" {
			asideMu.Lock()
			asidePuts[p.SessionID] = p.State
			asideMu.Unlock()
			select {
			case asideCh <- p.SessionID:
			default:
			}
		}
	})
	liveSID := "44444444-4444-4444-8444-444444444444"
	liveCwd := ph.herdr.cwd
	ph.call(t, "session.start", map[string]any{
		"session_id": liveSID, "cwd": liveCwd, "launcher": "claude",
		"boundary_constraints": map[string]any{"no_git_push_merge": true, "writable_roots": []string{liveCwd}},
	})
	ph.herdr.waitResumeArgv(t)
	liveProj := filepath.Join(ph.home, ".claude", "projects", "-bc-aside")
	if err := os.MkdirAll(liveProj, 0o700); err != nil {
		t.Fatal(err)
	}
	lu, _ := json.Marshal(map[string]any{"type": "user", "uuid": "u1", "sessionId": liveSID, "timestamp": now, "cwd": liveCwd, "message": map[string]any{"role": "user", "content": "audit"}})
	la, _ := json.Marshal(map[string]any{"type": "assistant", "uuid": "a1", "parentUuid": "u1", "sessionId": liveSID, "timestamp": now, "cwd": liveCwd, "message": map[string]any{"role": "assistant", "stop_reason": "end_turn", "content": []any{map[string]any{"type": "text", "text": "ok"}}}})
	lp := filepath.Join(liveProj, liveSID+".jsonl")
	if err := os.WriteFile(lp, append(append(lu, '\n'), append(la, '\n')...), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(lp, past, past)
	ph.herdr.mu.Lock()
	ph.herdr.started = true
	ph.herdr.sessionID = liveSID
	ph.herdr.onPrompt = func(text string) {
		entries, _ := os.ReadDir(liveProj)
		for _, e := range entries {
			id := strings.TrimSuffix(e.Name(), ".jsonl")
			if id != liveSID {
				line, _ := json.Marshal(map[string]any{
					"type": "user", "uuid": "u-prompt", "sessionId": id, "timestamp": time.Now().UTC().Format(time.RFC3339Nano), "cwd": liveCwd,
					"message": map[string]any{"role": "user", "content": strings.TrimSpace(text)},
				})
				if f, err := os.OpenFile(filepath.Join(liveProj, e.Name()), os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
					_, _ = f.Write(append(line, '\n'))
					_ = f.Close()
				}
			}
		}
	}
	ph.herdr.mu.Unlock()
	ph.call(t, "sessions.list", map[string]any{})
	aside := ph.call(t, "session.fork", map[string]any{"session_id": liveSID, "at_item_id": "a1", "side": true, "text": "quick question"})
	asideID, _ := aside["session_id"].(string)
	if asideID == "" {
		t.Fatalf("aside session.fork returned no session_id: %v", aside)
	}
	asideTimer := time.NewTimer(5 * time.Second)
	defer asideTimer.Stop()
	var asideState db.NodeSession
	for {
		asideMu.Lock()
		ns, ok := asidePuts[asideID]
		asideMu.Unlock()
		if ok && ns.BoundaryConstraints.Active() {
			asideState = ns
			break
		}
		select {
		case <-asideCh:
		case <-asideTimer.C:
			t.Fatalf("aside fork %s did not persist boundary_constraints: %+v", asideID, ns)
		}
	}
	if !asideState.BoundaryConstraints.NoGitPushMerge {
		t.Fatalf("aside fork dropped no_git_push_merge: %+v", asideState.BoundaryConstraints)
	}
}

func TestNodeFileTransferUploadEnforcesBoundaryConstraintsSymlinkEscape(t *testing.T) {
	const sid = "55555555-5555-4555-8555-555555555555"

	stateRaw, err := json.Marshal(map[string]any{
		"launcher":   "claude",
		"started_at": time.Now().UTC(),
		"boundary_constraints": proto.BoundaryConstraints{
			WritableRoots: []string{"~/work/repo/docs"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := newDocInterceptHarness(t, map[string]json.RawMessage{sid: stateRaw})
	repo := h.workCwd
	docs := filepath.Join(repo, "docs")
	outside := filepath.Join(h.home, "outside")
	for _, d := range []string{docs, outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	linkDir := filepath.Join(docs, "link")
	if err := os.Symlink(outside, linkDir); err != nil {
		t.Fatal(err)
	}
	danglingLink := filepath.Join(docs, "dangling")
	if err := os.Symlink(filepath.Join(outside, "notyet"), danglingLink); err != nil {
		t.Fatal(err)
	}

	bc := proto.BoundaryConstraints{WritableRoots: []string{docs}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. Symlink parent escape, nested missing directory behind symlink, symlink-as-dir, and dangling symlink must all be refused.
	for _, tc := range []struct {
		name   string
		params map[string]any
	}{
		{"symlink parent with explicit bc", map[string]any{
			"dest": proto.UploadDestPath, "path": filepath.Join(linkDir, "out.txt"), "name": "out.txt",
			"size": 3, "make_dirs": true, "boundary_constraints": bc, "cwd": repo,
		}},
		{"symlink parent with session_id only", map[string]any{
			"dest": proto.UploadDestPath, "path": filepath.Join(linkDir, "out2.txt"), "name": "out2.txt",
			"size": 3, "make_dirs": true, "session_id": sid,
		}},
		{"nested missing dir behind symlink", map[string]any{
			"dest": proto.UploadDestPath, "path": filepath.Join(linkDir, "newsub", "out.txt"), "name": "out.txt",
			"size": 3, "make_dirs": true, "boundary_constraints": bc, "cwd": repo,
		}},
		{"symlink directory target", map[string]any{
			"dest": proto.UploadDestPath, "path": linkDir, "name": "out.txt",
			"size": 3, "make_dirs": true, "boundary_constraints": bc, "cwd": repo,
		}},
		{"dangling symlink parent", map[string]any{
			"dest": proto.UploadDestPath, "path": filepath.Join(danglingLink, "out.txt"), "name": "out.txt",
			"size": 3, "make_dirs": true, "boundary_constraints": bc, "cwd": repo,
		}},
		{"relative writable_root blocks symlink escape", map[string]any{
			"dest": proto.UploadDestPath, "path": filepath.Join(linkDir, "rel.txt"), "name": "rel.txt",
			"size": 3, "make_dirs": true, "boundary_constraints": proto.BoundaryConstraints{WritableRoots: []string{"docs"}}, "cwd": repo,
		}},
		{"no_file_writes denies even in-root transfer", map[string]any{
			"dest": proto.UploadDestPath, "path": filepath.Join(docs, "blocked.txt"), "name": "blocked.txt",
			"size": 3, "make_dirs": true, "boundary_constraints": proto.BoundaryConstraints{NoFileWrites: true}, "cwd": repo,
		}},
	} {
		var begin map[string]any
		if err := h.peer.Call(ctx, "file.upload.begin", tc.params, &begin); err == nil {
			if id, _ := begin["upload_id"].(string); id != "" {
				_ = h.peer.Call(ctx, "file.upload.abort", map[string]any{"upload_id": id}, nil)
			}
			t.Fatalf("%s: file.upload.begin unexpectedly succeeded: %+v", tc.name, begin)
		}
	}
	if _, err := os.Stat(filepath.Join(outside, "newsub")); !os.IsNotExist(err) {
		t.Fatalf("symlink escape created directory outside writable_roots: %v", err)
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Fatalf("outside directory must remain empty after denied transfers, got %v (%v)", entries, err)
	}

	// 2. Legitimate in-root transfer succeeds (both absolute root and relative root with cwd) and echoes boundary_constraints=true.
	for _, tc := range []struct {
		name string
		root string
		dest string
	}{
		{"absolute root", docs, filepath.Join(docs, "ok.txt")},
		{"relative root with cwd", "docs", filepath.Join(docs, "sub", "rel-ok.txt")},
	} {
		var begin struct {
			UploadID            string `json:"upload_id"`
			BoundaryConstraints bool   `json:"boundary_constraints"`
		}
		if err := h.peer.Call(ctx, "file.upload.begin", map[string]any{
			"dest": proto.UploadDestPath, "path": tc.dest, "name": filepath.Base(tc.dest),
			"size": 5, "make_dirs": true, "cwd": repo,
			"boundary_constraints": proto.BoundaryConstraints{WritableRoots: []string{tc.root}},
		}, &begin); err != nil {
			t.Fatalf("%s: legitimate file.upload.begin failed: %v", tc.name, err)
		}
		if !begin.BoundaryConstraints {
			t.Fatalf("%s: file.upload.begin did not echo boundary_constraints=true", tc.name)
		}
		if err := h.peer.Call(ctx, "file.upload.chunk", map[string]any{"upload_id": begin.UploadID, "offset": 0, "data": []byte("hello")}, nil); err != nil {
			t.Fatalf("%s: file.upload.chunk failed: %v", tc.name, err)
		}
		var out proto.UploadedFile
		if err := h.peer.Call(ctx, "file.upload.end", map[string]any{"upload_id": begin.UploadID}, &out); err != nil {
			t.Fatalf("%s: file.upload.end failed: %v", tc.name, err)
		}
		got, err := os.ReadFile(tc.dest)
		if err != nil || string(got) != "hello" {
			t.Fatalf("%s: expected %q at %s, got %q (%v)", tc.name, "hello", tc.dest, got, err)
		}
	}
}
