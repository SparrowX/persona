package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/proto"
)

type cursorCaptureDevices struct {
	platformtest.FakeDevices
	modes chan string
}

func (d *cursorCaptureDevices) CallNode(_ context.Context, _, method string, params json.RawMessage) (json.RawMessage, error) {
	if method == "node.configure" {
		var body struct {
			CursorDefaultPermissionMode string `json:"cursor_default_permission_mode"`
		}
		if json.Unmarshal(params, &body) == nil && body.CursorDefaultPermissionMode != "" {
			d.modes <- body.CursorDefaultPermissionMode
		}
	}
	return json.RawMessage(`{"ok":true}`), nil
}

func waitCursorMode(t *testing.T, ch <-chan string, want string) {
	t.Helper()
	select {
	case got := <-ch:
		if got != want {
			t.Fatalf("pushed Cursor mode = %q, want %q", got, want)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for Cursor node.configure push %q", want)
	}
}

func TestUnifiedPermissionTierHTTPAndRollingUpgradeCompat(t *testing.T) {
	st := &platformtest.MemStore{}
	f := newPermissionSettingsHub()
	s := newPermissionManager(t, f, st, "assistant")

	type tierView struct {
		PermissionTier                string `json:"permission_tier"`
		DefaultPermissionMode         string `json:"default_permission_mode"`
		OrchestrationPolicy           string `json:"orchestration_policy"`
		AutoApproveReversibleSettings bool   `json:"auto_approve_reversible_settings"`
		ParkWatchAutoApprove          bool   `json:"park_watch_auto_approve"`
	}
	readView := func(mgr *assistant.Service) tierView {
		t.Helper()
		w := assistantHTTPRequest(t, mgr, http.MethodGet, "/api/v1/assistant", "assistant", "full", "")
		if w.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/assistant = %d %s", w.Code, w.Body.String())
		}
		var v tierView
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}

	// 1. Fresh install defaults to "default" (fail-closed) with guided orchestration and no auto-approvals.
	initial := readView(s)
	if initial.PermissionTier != proto.ModeDefault || initial.OrchestrationPolicy != settings.OrchestrationGuided ||
		initial.AutoApproveReversibleSettings || initial.ParkWatchAutoApprove {
		t.Fatalf("fresh install view = %+v", initial)
	}

	// 2. Escalating to full access without confirm_autonomous=true is rejected atomically.
	for _, body := range []string{
		`{"permission_tier":"bypassPermissions"}`,
		`{"permission_tier":"bypassPermissions","confirm_autonomous":false}`,
		`{"permission_tier":"autonomous"}`,
	} {
		w := assistantHTTPRequest(t, s, http.MethodPut, "/api/v1/assistant", "assistant", "full", body)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("body=%s: status=%d want 400 body=%s", body, w.Code, w.Body.String())
		}
		var errBody struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &errBody); err != nil || errBody.Code != settings.CodeFullAccessConfirmRequired {
			t.Fatalf("body=%s: error=%s want code=%s", body, w.Body.String(), settings.CodeFullAccessConfirmRequired)
		}
	}

	// 3. Switching to "auto" requires no full-access confirmation and enables reversible settings only.
	w := assistantHTTPRequest(t, s, http.MethodPut, "/api/v1/assistant", "assistant", "full", `{"permission_tier":"auto"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT auto = %d %s", w.Code, w.Body.String())
	}
	autoView := readView(s)
	if autoView.PermissionTier != "auto" || autoView.DefaultPermissionMode != "auto" ||
		autoView.OrchestrationPolicy != settings.OrchestrationGuided ||
		!autoView.AutoApproveReversibleSettings || autoView.ParkWatchAutoApprove {
		t.Fatalf("auto view = %+v", autoView)
	}

	// 4. Escalating to "bypassPermissions" with confirm_autonomous=true enables full access & autonomous orchestration.
	w = assistantHTTPRequest(t, s, http.MethodPut, "/api/v1/assistant", "assistant", "full",
		`{"permission_tier":"bypassPermissions","confirm_autonomous":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT bypassPermissions = %d %s", w.Code, w.Body.String())
	}
	fullView := readView(s)
	if fullView.PermissionTier != proto.ModeBypass || fullView.DefaultPermissionMode != proto.ModeBypass ||
		fullView.OrchestrationPolicy != settings.OrchestrationAutonomous ||
		!fullView.AutoApproveReversibleSettings || !fullView.ParkWatchAutoApprove {
		t.Fatalf("full-access view = %+v", fullView)
	}

	// 5. Reload from store preserves unified tier and derived effects.
	reloaded := newPermissionManager(t, f, st, "assistant")
	if got := readView(reloaded); got != fullView {
		t.Fatalf("reloaded view = %+v, want %+v", got, fullView)
	}

	// 6. Legacy client downgrading orchestration_policy to guided keeps permission_tier AND raw persisted fields consistent for rollback.
	w = assistantHTTPRequest(t, reloaded, http.MethodPut, "/api/v1/assistant", "assistant", "full", `{"orchestration_policy":"guided"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("legacy PUT guided = %d %s", w.Code, w.Body.String())
	}
	downgraded := readView(reloaded)
	if downgraded.PermissionTier != proto.ModeDefault || downgraded.DefaultPermissionMode != proto.ModeDefault ||
		downgraded.OrchestrationPolicy != settings.OrchestrationGuided ||
		downgraded.AutoApproveReversibleSettings || downgraded.ParkWatchAutoApprove {
		t.Fatalf("legacy guided downgrade view = %+v", downgraded)
	}
	var rawStored assistant.Settings
	if found, err := st.Setting(t.Context(), settings.ProfileKey, &rawStored); err != nil || !found {
		t.Fatalf("read stored profile: found=%v err=%v", found, err)
	}
	if rawStored.PermissionTier != proto.ModeDefault || rawStored.DefaultPermissionMode != proto.ModeDefault ||
		rawStored.OrchestrationPolicy != settings.OrchestrationGuided ||
		rawStored.AutoApproveReversibleSettings == nil || *rawStored.AutoApproveReversibleSettings ||
		rawStored.ParkWatchAutoApprove == nil || *rawStored.ParkWatchAutoApprove {
		t.Fatalf("stored profile after legacy guided downgrade has mixed rollback state: %+v", rawStored)
	}

	// 6b. Legacy default_permission_mode=bypassPermissions cannot escalate an explicit permission_tier without confirm_autonomous=true.
	w = assistantHTTPRequest(t, reloaded, http.MethodPut, "/api/v1/assistant", "assistant", "full", `{"default_permission_mode":"bypassPermissions"}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("legacy PUT default_permission_mode=bypassPermissions without confirm = %d %s, want 400", w.Code, w.Body.String())
	}
	var legErr struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &legErr); err != nil || legErr.Code != settings.CodeFullAccessConfirmRequired {
		t.Fatalf("legacy escalation error = %s, want code=%s", w.Body.String(), settings.CodeFullAccessConfirmRequired)
	}
	if got := readView(reloaded); got.PermissionTier != proto.ModeDefault || got.OrchestrationPolicy != settings.OrchestrationGuided {
		t.Fatalf("state changed after refused legacy default_permission_mode escalation: %+v", got)
	}

	// 7. acceptEdits is a canonical tier preserving guided orchestration and no auto-approvals.
	w = assistantHTTPRequest(t, reloaded, http.MethodPut, "/api/v1/assistant", "assistant", "full", `{"permission_tier":"acceptEdits"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT acceptEdits = %d %s", w.Code, w.Body.String())
	}
	editsView := readView(reloaded)
	if editsView.PermissionTier != "acceptEdits" || editsView.DefaultPermissionMode != "acceptEdits" ||
		editsView.OrchestrationPolicy != settings.OrchestrationGuided ||
		editsView.AutoApproveReversibleSettings || editsView.ParkWatchAutoApprove {
		t.Fatalf("acceptEdits view = %+v", editsView)
	}

	// 8. Legacy mode values written to permission_tier normalize deterministically to default without escalating.
	for _, legacy := range []string{"plan", "guided", "model_led"} {
		w = assistantHTTPRequest(t, reloaded, http.MethodPut, "/api/v1/assistant", "assistant", "full",
			`{"permission_tier":"`+legacy+`"}`)
		if w.Code != http.StatusOK {
			t.Fatalf("PUT legacy %q = %d %s", legacy, w.Code, w.Body.String())
		}
		v := readView(reloaded)
		if v.PermissionTier != proto.ModeDefault || v.DefaultPermissionMode != proto.ModeDefault || v.OrchestrationPolicy != settings.OrchestrationGuided {
			t.Fatalf("legacy %q view = %+v", legacy, v)
		}
	}
}

func TestPermissionTierSyncsOrchestrationToolAndCursorOnLegacyAndBatchWrites(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	st := &platformtest.MemStore{}
	hub := newPermissionSettingsHub()
	devs := &cursorCaptureDevices{modes: make(chan string, 16)}
	s := assistant.New(assistant.Options{
		ID: "assistant", Hub: hub, Devices: devs,
		Store: func() assistant.Store { return st },
		Logf:  safeBatchLogf(t),
	})
	t.Cleanup(s.Close)

	// Start from explicit Full access.
	w := assistantHTTPRequest(t, s, http.MethodPut, "/api/v1/assistant", "assistant", "full",
		`{"permission_tier":"bypassPermissions","confirm_autonomous":true}`)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT bypassPermissions = %d %s", w.Code, w.Body.String())
	}
	waitCursorMode(t, devs.modes, proto.ModeBypass)

	// 1. Legacy REST downgrade (orchestration_policy=guided) must push Cursor mode=default to connected nodes.
	w = assistantHTTPRequest(t, s, http.MethodPut, "/api/v1/assistant", "assistant", "full", `{"orchestration_policy":"guided"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("legacy PUT guided = %d %s", w.Code, w.Body.String())
	}
	waitCursorMode(t, devs.modes, proto.ModeDefault)

	// 2. Owner-approved persona_settings batch changing assistant.permission_tier + another key must push Cursor mode.
	callApprove := func(args string) proto.ToolResult {
		t.Helper()
		done := make(chan proto.ToolResult, 1)
		go func() {
			done <- s.Tool(ctx, assistant.ToolCall{
				Name:      "persona_settings",
				MachineID: "server",
				SessionID: "main-1",
				Arguments: json.RawMessage(args),
			})
		}()
		select {
		case card := <-hub.cards:
			yes := true
			raw, _ := json.Marshal(proto.Resolution{Allow: &yes})
			if _, err := s.Action(ctx, assistant.Action{Op: "answer", InteractionID: card.ID, Answer: raw}); err != nil {
				t.Fatalf("approve card: %v", err)
			}
		case res := <-done:
			t.Fatalf("expected confirmation card for %s, got immediate result err=%v %q", args, res.IsError, toolText(res))
		case <-ctx.Done():
			t.Fatalf("timed out waiting for card on %s", args)
		}
		res := <-done
		if res.IsError {
			t.Fatalf("tool %s returned error: %s", args, toolText(res))
		}
		return res
	}

	callApprove(`{"action":"batch","changes":[{"action":"set","key":"assistant.task_lessons","value":true},{"action":"set","key":"assistant.permission_tier","value":"bypassPermissions"}]}`)
	waitCursorMode(t, devs.modes, proto.ModeBypass)

	// 3. persona_settings set assistant.orchestration_policy=guided while explicit permission_tier=bypassPermissions
	// must actually downgrade the effective tier, persisted rollback fields, and Cursor mode.
	callApprove(`{"action":"set","key":"assistant.orchestration_policy","value":"guided"}`)
	waitCursorMode(t, devs.modes, proto.ModeDefault)
	w = assistantHTTPRequest(t, s, http.MethodGet, "/api/v1/assistant", "assistant", "full", "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/assistant = %d %s", w.Code, w.Body.String())
	}
	var after struct {
		PermissionTier        string `json:"permission_tier"`
		DefaultPermissionMode string `json:"default_permission_mode"`
		OrchestrationPolicy   string `json:"orchestration_policy"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &after); err != nil {
		t.Fatal(err)
	}
	if after.PermissionTier != proto.ModeDefault || after.DefaultPermissionMode != proto.ModeDefault || after.OrchestrationPolicy != settings.OrchestrationGuided {
		t.Fatalf("after orchestration_policy=guided tool write: %+v, want all downgraded to default/guided", after)
	}

	// 4. Setting acceptEdits via persona_settings pushes Cursor mode=acceptEdits.
	callApprove(`{"action":"set","key":"assistant.permission_tier","value":"acceptEdits"}`)
	waitCursorMode(t, devs.modes, "acceptEdits")

	// 5. A batch naming both assistant.permission_tier and assistant.orchestration_policy is refused as conflicting
	// rather than being order-dependent.
	conflictRes := s.Tool(ctx, assistant.ToolCall{
		Name:      "persona_settings",
		MachineID: "server",
		SessionID: "main-1",
		Arguments: json.RawMessage(`{"action":"batch","changes":[{"action":"set","key":"assistant.permission_tier","value":"auto"},{"action":"set","key":"assistant.orchestration_policy","value":"autonomous"}]}`),
	})
	if !conflictRes.IsError {
		t.Fatalf("expected conflicting batch with permission_tier + orchestration_policy to fail, got %q", toolText(conflictRes))
	}
}
