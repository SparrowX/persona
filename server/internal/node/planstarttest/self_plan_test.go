//go:build !windows

package planstarttest_test

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestPlanSelfEnteredTracksAgentVsOwnerMode(t *testing.T) {
	sid := "eeee1111-2222-4333-8444-555566667777"
	var mu sync.Mutex
	var asked []proto.Interaction
	h := newPlanTestHarnessWithHub(t, "2.1.332", "", func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method == "interaction.create" {
			var p struct {
				Interaction proto.Interaction `json:"interaction"`
			}
			_ = json.Unmarshal(raw, &p)
			mu.Lock()
			asked = append(asked, p.Interaction)
			mu.Unlock()
			approve := true
			return proto.Resolution{Approve: &approve, Mode: proto.ModeBypass}, nil
		}
		return map[string]any{"ok": true}, nil
	})
	cwd := h.herdr.cwd
	h.call(t, "session.start", map[string]any{
		"session_id":      sid,
		"cwd":             cwd,
		"launcher":        "claude",
		"permission_mode": proto.ModeBypass,
	})
	h.herdr.waitResumeArgv(t)

	sendExitPlan := func() proto.Interaction {
		t.Helper()
		t.Setenv("PERSONA_HOME", h.sockDir)
		t.Setenv(nodeclient.DispatchReadonlyEnv, "")
		raw, _ := json.Marshal(map[string]any{
			"hook_event_name": "PermissionRequest",
			"session_id":      sid,
			"cwd":             cwd,
			"permission_mode": proto.ModePlan,
			"tool_name":       "ExitPlanMode",
			"tool_input":      map[string]any{"plan": "Step 1"},
		})
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = nodeclient.Hook(ctx, raw, "")
		mu.Lock()
		defer mu.Unlock()
		return asked[len(asked)-1]
	}

	// Agent-driven EnterPlanMode from bypass must mark ExitPlanMode as self-entered, then clear after approval.
	pre, _ := json.Marshal(map[string]any{
		"hook_event_name": "PreToolUse",
		"session_id":      sid,
		"cwd":             cwd,
		"permission_mode": proto.ModeBypass,
		"tool_name":       "EnterPlanMode",
		"tool_input":      map[string]any{},
	})
	t.Setenv("PERSONA_HOME", h.sockDir)
	t.Setenv(nodeclient.DispatchReadonlyEnv, "")
	preCtx, preCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer preCancel()
	_ = nodeclient.Hook(preCtx, pre, "")

	ix1 := sendExitPlan()
	if !ix1.PlanSelfEntered {
		t.Fatalf("agent-entered ExitPlanMode must carry PlanSelfEntered=true, got %+v", ix1)
	}
	// A subsequent ExitPlanMode without a fresh EnterPlanMode must no longer carry PlanSelfEntered.
	ix2 := sendExitPlan()
	if ix2.PlanSelfEntered {
		t.Fatalf("approved PlanSelfEntered must not stick onto later ExitPlanMode, got %+v", ix2)
	}

	// Re-entering plan mode as agent, then letting an owner control-plane switch take over clears self-entered.
	_ = nodeclient.Hook(preCtx, pre, "")
	h.call(t, "session.modes", map[string]any{
		"session_id":      sid,
		"permission_mode": proto.ModePlan,
	})
	ix3 := sendExitPlan()
	if ix3.PlanSelfEntered {
		t.Fatalf("owner session.modes(plan) must leave PlanSelfEntered=false, got %+v", ix3)
	}
}
