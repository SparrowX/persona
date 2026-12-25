package secgate

import (
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestPlanThenStateHelpers(t *testing.T) {
	t.Run("preserve_on_plan_and_clear_on_nonplan", func(t *testing.T) {
		got, changed := PreserveOrClearPlanThen(proto.ModeBypass, "", "", proto.ModePlan, false)
		if !changed || got != proto.ModeBypass {
			t.Fatalf("PreserveOrClearPlanThen(bypass->plan) = (%q, %v), want (%q, true)", got, changed, proto.ModeBypass)
		}
		got, changed = PreserveOrClearPlanThen("", "", "acceptEdits", proto.ModePlan, false)
		if !changed || got != "acceptEdits" {
			t.Fatalf("PreserveOrClearPlanThen(fallback acceptEdits->plan) = (%q, %v)", got, changed)
		}
		got, changed = PreserveOrClearPlanThen(proto.ModePlan, proto.ModeBypass, "", "acceptEdits", false)
		if !changed || got != "" {
			t.Fatalf("PreserveOrClearPlanThen(plan->acceptEdits) = (%q, %v), want empty clear", got, changed)
		}
		got, changed = PreserveOrClearPlanThen("", proto.ModeBypass, proto.ModePlan, "acceptEdits", false)
		if !changed || got != "" {
			t.Fatalf("PreserveOrClearPlanThen(fallback plan->acceptEdits) = (%q, %v), want empty clear", got, changed)
		}
	})

	t.Run("readonly_and_invalid_values", func(t *testing.T) {
		if got := ExitPlanThen(true, proto.ModeBypass, proto.ModeBypass); got != "" {
			t.Fatalf("ExitPlanThen(readonly) = %q, want empty", got)
		}
		if got := ExitPlanThen(false, "", proto.ModeBypass); got != proto.ModeBypass {
			t.Fatalf("ExitPlanThen(appMode fallback) = %q, want %q", got, proto.ModeBypass)
		}
		if got := ExitPlanThen(false, "stale_unknown", "acceptEdits"); got != "stale_unknown" {
			t.Fatalf("ExitPlanThen(raw PlanThen) = %q, want stale_unknown", got)
		}
		if got := ResolvedPlanAfterMode("stale_unknown", "acceptEdits", proto.ModeDefault, false); got != "acceptEdits" {
			t.Fatalf("ResolvedPlanAfterMode(stale PlanThen) = %q, want acceptEdits", got)
		}
		if got, changed := PreserveOrClearPlanThen(proto.ModeBypass, "", "", proto.ModePlan, true); changed || got != "" {
			t.Fatalf("PreserveOrClearPlanThen(readonly) = (%q, %v)", got, changed)
		}
		if got := ResolvedPlanAfterMode("", "unknown_mode", "also_invalid", false); got != proto.ModeDefault {
			t.Fatalf("ResolvedPlanAfterMode(invalid) = %q, want %q", got, proto.ModeDefault)
		}
		if got := ResolvedPlanAfterMode("", proto.ModePlan, proto.ModeBypass, false); got != proto.ModeBypass {
			t.Fatalf("ResolvedPlanAfterMode(res=plan) = %q, want %q", got, proto.ModeBypass)
		}
		if got := ResolvedPlanAfterMode(proto.ModeBypass, proto.ModeBypass, proto.ModeBypass, true); got != proto.ModeDefault {
			t.Fatalf("ResolvedPlanAfterMode(readonly) = %q, want %q", got, proto.ModeDefault)
		}
	})

	t.Run("enter_plan_state_and_decisions", func(t *testing.T) {
		then, self, changed := EnterPlanState(proto.ModeBypass, "", "", false, false)
		if !changed || !self || then != proto.ModeBypass {
			t.Fatalf("EnterPlanState(bypass) = (%q, %v, %v), want (%q, true, true)", then, self, changed, proto.ModeBypass)
		}
		then, self, changed = EnterPlanState(proto.ModePlan, "", proto.ModePlan, false, false)
		if changed || self || then != "" {
			t.Fatalf("EnterPlanState(already plan) = (%q, %v, %v), want (\"\", false, false)", then, self, changed)
		}
		if got := PlanDenyMessage(proto.Resolution{ReceiptMessage: "custom"}); got != "custom" {
			t.Fatalf("PlanDenyMessage(receipt) = %q", got)
		}
		if got := PlanDenyMessage(proto.Resolution{Feedback: "shrink scope"}); !containsAll(got, "打回了这个计划", "shrink scope") {
			t.Fatalf("PlanDenyMessage(feedback) = %q", got)
		}
		var ix proto.Interaction
		PrepareExitPlan([]byte(`{"plan":"Ship"}`), &ix, proto.ModeBypass, true)
		if ix.Kind != proto.IxPlan || ix.Plan != "Ship" || ix.PlanThen != proto.ModeBypass || !ix.PlanSelfEntered {
			t.Fatalf("PrepareExitPlan = %+v", ix)
		}
		dec := PlanAllowDecision([]byte(`{"plan":"p"}`), proto.ModeBypass)
		if dec["behavior"] != "allow" || len(dec["updatedPermissions"].([]any)) != 1 {
			t.Fatalf("PlanAllowDecision = %+v", dec)
		}
	})
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		if len(s) == 0 || !stringsContains(s, sub) {
			return false
		}
	}
	return true
}

func stringsContains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return len(sub) == 0
}
