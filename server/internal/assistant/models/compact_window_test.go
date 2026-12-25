package models

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func compactWindowRequest(t *testing.T, s *Component, role, method, path, body string) (int, map[string]any) {
	t.Helper()
	p, query, _ := cutPathQuery(path)
	hdr := map[string][]string{"Accept-Language": {"en"}}
	if role != "" {
		hdr["X-Persona-Role"] = []string{role}
	}
	res, err := serveHTTP(context.Background(), s.host.(*serviceHost), assistantwire.HTTPRequest{
		Method: method,
		Path:   p,
		Query:  query,
		Body:   []byte(body),
		Header: hdr,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	_ = json.Unmarshal(res.Body, &out)
	return res.Status, out
}

func cutPathQuery(path string) (string, string, bool) {
	for i := range len(path) {
		if path[i] == '?' {
			return path[:i], path[i+1:], true
		}
	}
	return path, "", false
}

func TestCompactWindowRoutesAndAuthValidation(t *testing.T) {
	s, f := pickFixtureM8(t)
	f.setSessions("server",
		proto.Session{SessionID: "main", Assistant: true, Launcher: "gw", Model: "m1"},
		proto.Session{SessionID: "codex-chat", Assistant: true, Launcher: "codex-gw", Model: "gpt"},
		proto.Session{SessionID: "native-claude", Assistant: true, Launcher: "claude", Model: "claude-opus-4-6"},
		proto.Session{SessionID: "agy-chat", Assistant: true, Launcher: "agy", Model: "gemini-3-pro"},
		proto.Session{SessionID: "unmanaged-codex", Assistant: true, Launcher: "cx", Model: "gpt-5"},
		proto.Session{SessionID: "agent", Launcher: "claude"},
	)

	// GET on managed Claude (main) returns inherit (null), global 400000, inherits_global=true, supported=true.
	code, out := compactWindowRequest(t, s, "answer", http.MethodGet, "/api/v1/assistant/conversations/main/compact-window?machine_id=server", "")
	if code != http.StatusOK || out["override"] != nil || out["global"] != float64(400_000) || out["inherits_global"] != true || out["supported"] != true || out["launcher"] != "gw" || out["model"] != "m1" {
		t.Fatalf("GET main: %d %+v", code, out)
	}

	// GET on managed Codex (ordinary chat) returns supported=true and inherits_global=false;
	// AGY and unmanaged Codex return supported=false.
	for _, tc := range []struct {
		sid            string
		supported      bool
		inheritsGlobal bool
	}{
		{"codex-chat", true, false},
		{"native-claude", true, false},
		{"agy-chat", false, false},
		{"unmanaged-codex", false, false},
	} {
		code, out := compactWindowRequest(t, s, "full", http.MethodGet, "/api/v1/assistant/conversations/"+tc.sid+"/compact-window?machine_id=server", "")
		if code != http.StatusOK || out["supported"] != tc.supported || out["inherits_global"] != tc.inheritsGlobal {
			t.Fatalf("GET %s: code=%d supported=%v inherits_global=%v want supported=%v inherits_global=%v (%+v)", tc.sid, code, out["supported"], out["inherits_global"], tc.supported, tc.inheritsGlobal, out)
		}
	}

	// Non-assistant Agent session, invalid ID, unknown machine rejected.
	if code, _ := compactWindowRequest(t, s, "full", http.MethodGet, "/api/v1/assistant/conversations/agent/compact-window?machine_id=server", ""); code != http.StatusBadRequest {
		t.Fatalf("GET non-assistant agent: %d, want 400", code)
	}
	if code, _ := compactWindowRequest(t, s, "full", http.MethodGet, "/api/v1/assistant/conversations/bad%20id/compact-window", ""); code != http.StatusBadRequest {
		t.Fatalf("GET bad id: %d, want 400", code)
	}
	if code, _ := compactWindowRequest(t, s, "full", http.MethodGet, "/api/v1/assistant/conversations/main/compact-window?machine_id=missing", ""); code != http.StatusNotFound {
		t.Fatalf("GET unknown machine: %d, want 404", code)
	}

	// Read-only (answer) role cannot PUT or DELETE.
	if code, _ := compactWindowRequest(t, s, "answer", http.MethodPut, "/api/v1/assistant/conversations/main/compact-window", `{"machine_id":"server","override":600000}`); code != http.StatusForbidden {
		t.Fatalf("PUT with answer role: %d, want 403", code)
	}
	if code, _ := compactWindowRequest(t, s, "answer", http.MethodDelete, "/api/v1/assistant/conversations/main/compact-window?machine_id=server", ""); code != http.StatusForbidden {
		t.Fatalf("DELETE with answer role: %d, want 403", code)
	}

	// Out-of-range override and unsupported launcher rejected.
	if code, _ := compactWindowRequest(t, s, "full", http.MethodPut, "/api/v1/assistant/conversations/main/compact-window", `{"machine_id":"server","override":50000}`); code != http.StatusBadRequest {
		t.Fatalf("PUT 50000: %d, want 400", code)
	}
	if code, _ := compactWindowRequest(t, s, "full", http.MethodPut, "/api/v1/assistant/conversations/agy-chat/compact-window", `{"machine_id":"server","override":600000}`); code != http.StatusBadRequest {
		t.Fatalf("PUT unsupported agy launcher: %d, want 400", code)
	}

	// PUT explicit cap persists without altering global setting.
	code, out = compactWindowRequest(t, s, "full", http.MethodPut, "/api/v1/assistant/conversations/main/compact-window", `{"machine_id":"server","override":600000}`)
	if code != http.StatusOK || out["ok"] != true || out["override"] != float64(600_000) || out["global"] != float64(400_000) {
		t.Fatalf("PUT 600000: %d %+v", code, out)
	}

	// PUT 0 forces launcher default (opt out of global cap).
	code, out = compactWindowRequest(t, s, "full", http.MethodPut, "/api/v1/assistant/conversations/main/compact-window", `{"machine_id":"server","override":0}`)
	if code != http.StatusOK || out["override"] != float64(0) || out["global"] != float64(400_000) {
		t.Fatalf("PUT 0: %d %+v", code, out)
	}

	// DELETE clears back to inherit (null).
	code, out = compactWindowRequest(t, s, "full", http.MethodDelete, "/api/v1/assistant/conversations/main/compact-window?machine_id=server", "")
	if code != http.StatusOK || out["ok"] != true || out["override"] != nil {
		t.Fatalf("DELETE: %d %+v", code, out)
	}

	// PUT null also clears back to inherit.
	compactWindowRequest(t, s, "full", http.MethodPut, "/api/v1/assistant/conversations/main/compact-window", `{"machine_id":"server","override":200000}`)
	code, out = compactWindowRequest(t, s, "full", http.MethodPut, "/api/v1/assistant/conversations/main/compact-window", `{"machine_id":"server","override":null}`)
	if code != http.StatusOK || out["override"] != nil {
		t.Fatalf("PUT null: %d %+v", code, out)
	}
}

func TestCompactWindowModelSwitchPreservationAndPutResolution(t *testing.T) {
	ctx := context.Background()
	s, f := pickFixtureM8(t)
	f.setSessions("server",
		proto.Session{SessionID: "main", Assistant: true, Launcher: "gw", Model: "m1"},
		proto.Session{SessionID: "ordinary", Assistant: true, Launcher: "gw", Model: "m1"},
	)

	// Set override for main on gw:m1 -> 200k.
	if err := s.SetCompactWindowOverride(ctx, "main", "server", "gw", "m1", ptrInt(200_000)); err != nil {
		t.Fatal(err)
	}
	// Switch main's pick to gw:m2 -> m2 has no override (inherits global 400k), while gw:m1 stays 200k.
	if err := s.SetModelPick(ctx, "main", &ModelPick{MachineID: "server", Launcher: "gw", Model: "m2", At: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	pM2 := map[string]any{"launcher": "gw", "model": "m2", "main_compact_window": 999}
	s.PutMainCompactWindow(ctx, 400_000, "server", "main", pM2, true)
	if pM2["main_compact_window"] != 400_000 {
		t.Fatalf("switched model m2 = %v, want global 400000", pM2["main_compact_window"])
	}

	// Set gw:m2 to 0 (force launcher default / opt out of global cap).
	if err := s.SetCompactWindowOverride(ctx, "main", "server", "gw", "m2", ptrInt(0)); err != nil {
		t.Fatal(err)
	}
	pM2OptOut := map[string]any{"launcher": "gw", "model": "m2", "main_compact_window": 999}
	s.PutMainCompactWindow(ctx, 400_000, "server", "main", pM2OptOut, true)
	if pM2OptOut["main_compact_window"] != 0 {
		t.Fatalf("m2 opt-out = %v, want 0", pM2OptOut["main_compact_window"])
	}

	// Relay without launcher/model in params resolves active pick (gw:m2 -> 0).
	pRelay := map[string]any{"session_id": "main", "text": "relay"}
	s.PutMainCompactWindow(ctx, 400_000, "server", "main", pRelay, true)
	if pRelay["main_compact_window"] != 0 {
		t.Fatalf("relay on active pick m2 = %v, want 0", pRelay["main_compact_window"])
	}

	// Switch back to gw:m1 -> original 200k override is preserved!
	if err := s.SetModelPick(ctx, "main", &ModelPick{MachineID: "server", Launcher: "gw", Model: "m1", At: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	pM1 := map[string]any{"launcher": "gw", "model": "m1"}
	s.PutMainCompactWindow(ctx, 400_000, "server", "main", pM1, true)
	if pM1["main_compact_window"] != 200_000 {
		t.Fatalf("switched back to m1 = %v, want preserved 200000", pM1["main_compact_window"])
	}

	// Ordinary conversation without override deletes caller-supplied main_compact_window.
	pOrd := map[string]any{"launcher": "gw", "model": "m1", "main_compact_window": 1}
	s.PutMainCompactWindow(ctx, 400_000, "server", "ordinary", pOrd, false)
	if _, exists := pOrd["main_compact_window"]; exists {
		t.Fatalf("ordinary conversation without override should delete main_compact_window: %+v", pOrd)
	}

	// Ordinary conversation with explicit override carries main_compact_window!
	if err := s.SetCompactWindowOverride(ctx, "ordinary", "server", "gw", "m1", ptrInt(600_000)); err != nil {
		t.Fatal(err)
	}
	pOrdOverride := map[string]any{"launcher": "gw", "model": "m1", "main_compact_window": 1}
	s.PutMainCompactWindow(ctx, 400_000, "server", "ordinary", pOrdOverride, false)
	if pOrdOverride["main_compact_window"] != 600_000 {
		t.Fatalf("ordinary conversation with override = %v, want 600000", pOrdOverride["main_compact_window"])
	}
}

type logicalPickTestHost struct {
	Host
	conv *db.LogicalConversation
}

func (h logicalPickTestHost) LogicalPickConversation(_ context.Context, machine, session string) (*db.LogicalConversation, error) {
	if h.conv != nil && h.conv.MachineID == machine && h.conv.SessionID == session {
		return h.conv, nil
	}
	return nil, nil
}

func TestCompactWindowSegmentSwitchAndHandoffInheritance(t *testing.T) {
	ctx := context.Background()
	s, f := pickFixtureM8(t)
	f.setSessions("server", proto.Session{SessionID: "main", Assistant: true, Launcher: "gw", Model: "m1"})

	// Save per-model overrides on main.
	if err := s.SetCompactWindowOverride(ctx, "main", "server", "gw", "m1", ptrInt(200_000)); err != nil {
		t.Fatal(err)
	}
	if err := s.SetCompactWindowOverride(ctx, "main", "server", "codex-gw", "gpt", ptrInt(600_000)); err != nil {
		t.Fatal(err)
	}

	// Simulate logical segment switch (epoch 2 on codex-gw:gpt) keeping the same public session ID "main".
	origHost := s.host
	s.host = logicalPickTestHost{
		Host: origHost,
		conv: &db.LogicalConversation{
			MachineID: "server",
			SessionID: "main",
			Epoch:     2,
			Segments: []logwire.Segment{
				{ID: "seg-1", Ordinal: 1, MachineID: "server", SessionID: "main", Launcher: "gw", Model: "m1", State: "closed"},
				{ID: "seg-2", Ordinal: 2, MachineID: "server", SessionID: "phys-2", Launcher: "codex-gw", Model: "gpt", State: "active"},
			},
		},
	}

	res, err := serveHTTP(ctx, f, assistantwire.HTTPRequest{
		Method: http.MethodGet,
		Path:   "/api/v1/assistant/conversations/main/compact-window",
		Query:  "machine_id=server",
		Header: map[string][]string{"Accept-Language": {"en"}, "X-Persona-Role": {"full"}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	_ = json.Unmarshal(res.Body, &out)
	if res.Status != http.StatusOK || out["launcher"] != "codex-gw" || out["model"] != "gpt" || out["override"] != float64(600_000) || out["supported"] != true {
		t.Fatalf("GET after segment switch: %d %+v", res.Status, out)
	}
	pSeg := map[string]any{"session_id": "main"}
	s.PutMainCompactWindow(ctx, 400_000, "server", "main", pSeg, true)
	if pSeg["main_compact_window"] != 600_000 {
		t.Fatalf("PutMainCompactWindow after segment switch = %v, want 600000", pSeg["main_compact_window"])
	}
	s.host = origHost

	// Simulate main conversation handoff (new main session ID "main-2"): overrides are carried over.
	if err := s.InheritCompactWindowOverrides(ctx, "main", "main-2"); err != nil {
		t.Fatal(err)
	}
	if got := s.CompactWindowOverride(ctx, "main-2", "gw", "m1"); got == nil || *got != 200_000 {
		t.Fatalf("inherited gw:m1 on main-2 = %v, want 200000", got)
	}
	if got := s.CompactWindowOverride(ctx, "main-2", "codex-gw", "gpt"); got == nil || *got != 600_000 {
		t.Fatalf("inherited codex-gw:gpt on main-2 = %v, want 600000", got)
	}
	// The replacement's very first send resolves the inherited override: startMainLocked copies it before the
	// first assistant.send, so the node never launches on the global window and restarts on turn two (#41213).
	firstSend := map[string]any{"launcher": "gw", "model": "m1", "is_main": true}
	s.PutMainCompactWindow(ctx, 400_000, "server", "main-2", firstSend, true)
	if firstSend["main_compact_window"] != 200_000 {
		t.Fatalf("replacement first send window = %v, want inherited 200000", firstSend["main_compact_window"])
	}
	// Verify persistence under OverridesSettingKey in the settings store.
	var stored map[string]maincompact.ConversationOverrides
	if _, err := s.host.Store().Setting(ctx, maincompact.OverridesSettingKey, &stored); err != nil {
		t.Fatal(err)
	}
	if w1, ok1 := stored["main-2"].WindowFor("gw", "m1"); !ok1 || w1 != 200_000 {
		t.Fatalf("persisted store entry for main-2 gw:m1 = %d (%v), want 200000", w1, ok1)
	}
	if w2, ok2 := stored["main-2"].WindowFor("codex-gw", "gpt"); !ok2 || w2 != 600_000 {
		t.Fatalf("persisted store entry for main-2 codex-gw:gpt = %d (%v), want 600000", w2, ok2)
	}
}

func TestCompactWindowCanonicalModelLookupWithFoldedEffort(t *testing.T) {
	ctx := context.Background()
	s, f := pickFixtureM8(t)
	// Configure a managed Codex channel that folds effort into the wire model ID (gpt-5-low / gpt-5-high -> canonical gpt-5).
	putLaunchers(t, s, StoredLauncher{
		ManagedLauncher: proto.ManagedLauncher{
			Name:    "codex-fold",
			Agent:   "codex",
			BaseURL: "https://gw.example.com",
			Models:  []proto.ProviderModel{{ID: "gpt-5-low"}, {ID: "gpt-5-high"}},
		},
	})
	f.setSessions("server", proto.Session{SessionID: "main", Assistant: true, Launcher: "codex-fold", Model: "gpt-5-high"})

	// Save override under canonical model "gpt-5" (as PUT /compact-window does from the persisted pick).
	if err := s.SetCompactWindowOverride(ctx, "main", "server", "codex-fold", "gpt-5", ptrInt(600_000)); err != nil {
		t.Fatal(err)
	}

	// Direct send where WithBindingTurn/WithExecTurn rewrote p["model"] to the folded wire ID "gpt-5-high"
	// while p["exec"] carries canonical Spec.Model "gpt-5".
	pFoldedExec := map[string]any{
		"launcher": "codex-fold",
		"model":    "gpt-5-high",
		"exec": proto.ExecTurn{
			Spec:      proto.ExecutionSpec{Runtime: "codex", Channel: "codex-fold", Model: "gpt-5", Effort: "high"},
			WireModel: "gpt-5-high",
		},
	}
	s.PutMainCompactWindow(ctx, 400_000, "server", "main", pFoldedExec, true)
	if pFoldedExec["main_compact_window"] != 600_000 {
		t.Fatalf("folded exec turn lookup = %v, want 600000", pFoldedExec["main_compact_window"])
	}

	// Queued send where p["exec"] crossed JSON as map[string]any.
	pQueuedExec := map[string]any{
		"launcher": "codex-fold",
		"model":    "gpt-5-high",
		"exec":     map[string]any{"spec": map[string]any{"model": "gpt-5", "effort": "high"}, "wire_model": "gpt-5-high"},
	}
	s.PutMainCompactWindow(ctx, 400_000, "server", "main", pQueuedExec, true)
	if pQueuedExec["main_compact_window"] != 600_000 {
		t.Fatalf("queued JSON exec lookup = %v, want 600000", pQueuedExec["main_compact_window"])
	}

	// Relay/autocompact path without p["exec"] (folded wire ID on p["model"] or session row) still canonicalizes to "gpt-5".
	pWireOnly := map[string]any{"launcher": "codex-fold", "model": "gpt-5-high"}
	s.PutMainCompactWindow(ctx, 400_000, "server", "main", pWireOnly, true)
	if pWireOnly["main_compact_window"] != 600_000 {
		t.Fatalf("wire-only folded model lookup = %v, want 600000", pWireOnly["main_compact_window"])
	}
	if w, ok := s.ResolvedCompactWindow(ctx, "server", "main"); !ok || w != 600_000 {
		t.Fatalf("ResolvedCompactWindow on folded row = (%d, %v), want (600000, true)", w, ok)
	}

	// GET route with folded model query or folded session row returns canonical model "gpt-5" and its 600K override.
	code, out := compactWindowRequest(t, s, "full", http.MethodGet, "/api/v1/assistant/conversations/main/compact-window?machine_id=server&launcher=codex-fold&model=gpt-5-high", "")
	if code != http.StatusOK || out["model"] != "gpt-5" || out["override"] != float64(600_000) {
		t.Fatalf("GET folded model query: %d %+v", code, out)
	}
}

func ptrInt(v int) *int { return &v }
