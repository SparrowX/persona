//go:build unix

package hubedge

import (
	"errors"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Deterministic witness tables below cover every branch of the handover child
// probation state machine so the rapid property tests below only need to
// assert invariants over randomized sequences, never flaky hit counts.

func requireWitnessCoverage(t *testing.T, name string, counts map[string]int) {
	t.Helper()
	for branch, count := range counts {
		if count == 0 {
			t.Fatalf("%s: witness branch %q was never exercised", name, branch)
		}
	}
}

func TestChildProbationDeterministicBranches(t *testing.T) {
	counts := map[string]int{}
	mark := func(branch string) { counts[branch]++ }

	// Confirmation wins first, then failure and halt attempts are refused.
	var confirmed ChildProbationTracker
	if !confirmed.MarkConfirmed() {
		t.Fatal("MarkConfirmed on pending tracker = false")
	}
	mark("confirm_pending")
	if !confirmed.MarkConfirmed() {
		t.Fatal("MarkConfirmed on confirmed tracker = false")
	}
	mark("confirm_idempotent")
	if confirmed.MarkFailed("late failure") {
		t.Fatal("MarkFailed after confirmation = true")
	}
	mark("fail_after_confirm_refused")
	var confirmAborts int
	if confirmed.ShouldHaltRespawn(true, "7", errors.New("exit 1"), 0, false, func() { confirmAborts++ }, nil) {
		t.Fatal("ShouldHaltRespawn after confirmation = true")
	}
	mark("halt_after_confirm_refused")
	if confirmAborts != 0 {
		t.Fatalf("abortHold called %d times after confirmation", confirmAborts)
	}
	if observeWakeClosed(&confirmed) {
		t.Fatal("Wake channel closed after confirmation")
	}
	mark("wake_open_confirmed")
	if c, why := confirmed.EvaluateConfirmStep(time.Now(), 8, time.Now().Add(-time.Second), false, false, true); !c || why != "" {
		t.Fatalf("confirmed EvaluateConfirmStep at deadline = (%v,%q), want confirmed", c, why)
	}
	mark("eval_expired_confirmed_stays")

	// Failure wins first, then confirmation is refused and wake is closed.
	var failed ChildProbationTracker
	if !failed.MarkFailed("") {
		t.Fatal("MarkFailed on pending tracker = false")
	}
	mark("fail_pending")
	if failed.MarkFailed("again") {
		t.Fatal("repeated MarkFailed after failure = true, want false")
	}
	mark("fail_repeat_is_noop")
	if failed.MarkConfirmed() {
		t.Fatal("MarkConfirmed after failure = true")
	}
	mark("confirm_after_fail_refused")
	failedFlag, reason := failed.Failed()
	if !failedFlag || strings.TrimSpace(reason) == "" || reason == "again" {
		t.Fatalf("Failed after empty-reason failure = (%v,%q), want normalized non-empty reason", failedFlag, reason)
	}
	mark("fail_empty_reason_normalized")
	if !observeWakeClosed(&failed) {
		t.Fatal("Wake channel open after failure")
	}
	mark("wake_closed_failed")
	if c, why := failed.EvaluateConfirmStep(time.Now(), 9, time.Now().Add(time.Hour), true, true, false); c || why == "" {
		t.Fatalf("failed EvaluateConfirmStep = (%v,%q), want rollback reason", c, why)
	}
	mark("eval_failed_rollback")
	var repeatAborts int
	if !failed.ShouldHaltRespawn(true, "9", errors.New("late exit"), 0, false, func() { repeatAborts++ }, nil) {
		t.Fatal("ShouldHaltRespawn after failure = false, want true")
	}
	mark("halt_after_fail_true_no_abort")
	if repeatAborts != 0 {
		t.Fatalf("abortHold called %d times on repeat halt, want 0", repeatAborts)
	}

	// Eligible pending exit aborts the hold once and records the exit reason.
	var halted ChildProbationTracker
	aborts := 0
	if !halted.ShouldHaltRespawn(true, "10", errors.New("exit status 3"), 0, false, func() { aborts++ }, nil) {
		t.Fatal("ShouldHaltRespawn on eligible pending tracker = false")
	}
	mark("halt_eligible_pending")
	if aborts != 1 {
		t.Fatalf("abortHold called %d times on eligible halt, want 1", aborts)
	}
	if _, why := halted.Failed(); why != "exit status 3" {
		t.Fatalf("Failed reason = %q, want exit status 3", why)
	}
	var nilExit ChildProbationTracker
	if !nilExit.ShouldHaltRespawn(true, "11", nil, 0, false, nil, nil) {
		t.Fatal("ShouldHaltRespawn with nil exit error = false")
	}
	if _, why := nilExit.Failed(); why != "exited 0 before confirming" {
		t.Fatalf("nil-exit failure reason = %q", why)
	}
	mark("halt_eligible_nil_exit")

	// Ineligible halt variants report false and leave state untouched.
	for _, tc := range []struct {
		name           string
		canRollback    bool
		spec           string
		confirmedTotal int64
		hasBusConn     bool
	}{
		{"no_rollback", false, "10", 0, false},
		{"empty_spec", true, "", 0, false},
		{"malformed_spec", true, "x", 0, false},
		{"takeback_spec", true, "10:takeback", 0, false},
		{"confirmed_total", true, "10", 1, false},
		{"bus_conn", true, "10", 0, true},
	} {
		var tr ChildProbationTracker
		if tr.ShouldHaltRespawn(tc.canRollback, tc.spec, errors.New("exit 1"), tc.confirmedTotal, tc.hasBusConn, func() {
			t.Fatalf("%s: abortHold called for ineligible halt", tc.name)
		}, nil) {
			t.Fatalf("%s: ShouldHaltRespawn = true, want false", tc.name)
		}
		if tr.Confirmed() {
			t.Fatalf("%s: ineligible halt confirmed the tracker", tc.name)
		}
		if failed, _ := tr.Failed(); failed {
			t.Fatalf("%s: ineligible halt failed the tracker", tc.name)
		}
		mark("halt_ineligible_" + tc.name)
	}

	// EvaluateConfirmStep branches on health, deadline and hold state.
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	deadline := now.Add(20 * time.Second)
	var healthy ChildProbationTracker
	if c, why := healthy.EvaluateConfirmStep(now, 12, deadline, true, true, false); !c || why != "" {
		t.Fatalf("healthy evaluation = (%v,%q), want confirmed", c, why)
	}
	mark("eval_healthy_confirms")
	var healthyAtDeadline ChildProbationTracker
	if c, why := healthyAtDeadline.EvaluateConfirmStep(deadline, 13, deadline, true, true, false); !c || why != "" {
		t.Fatalf("healthy evaluation at deadline = (%v,%q), want confirmed", c, why)
	}
	mark("eval_healthy_at_deadline")
	for _, tc := range []struct {
		name                     string
		dbOK, busConnected, hold bool
	}{
		{"holding", true, true, true},
		{"db_down", false, true, false},
		{"bus_down", true, false, false},
	} {
		var tr ChildProbationTracker
		if c, why := tr.EvaluateConfirmStep(now, 14, deadline, tc.dbOK, tc.busConnected, tc.hold); c || why != "" {
			t.Fatalf("%s evaluation before deadline = (%v,%q), want wait", tc.name, c, why)
		}
		mark("eval_wait_" + tc.name)
	}
	var timedOut ChildProbationTracker
	if c, why := timedOut.EvaluateConfirmStep(deadline, 15, deadline, false, true, false); c || !strings.Contains(why, "did not confirm within") {
		t.Fatalf("timeout evaluation = (%v,%q), want timeout rollback", c, why)
	}
	mark("eval_timeout_fails")
	if timedOut.Confirmed() {
		t.Fatal("timeout evaluation confirmed the tracker")
	}
	if failed, _ := timedOut.Failed(); !failed || !observeWakeClosed(&timedOut) {
		t.Fatal("timeout evaluation did not fail and close wake")
	}
	mark("eval_timeout_failed_state")
	var zeroDeadline ChildProbationTracker
	if c, why := zeroDeadline.EvaluateConfirmStep(now, 16, time.Time{}, true, true, true); c || why != "" {
		t.Fatalf("zero-deadline holding evaluation = (%v,%q), want wait", c, why)
	}
	mark("eval_zero_deadline_wait")

	requireWitnessCoverage(t, "ChildProbationTracker", counts)
}

type probationOracle struct {
	confirmed  bool
	failed     bool
	abortCalls int
}

func (o *probationOracle) shouldHaltEligible() bool {
	if o.confirmed {
		return false
	}
	if !o.failed {
		o.failed = true
		o.abortCalls++
	}
	return true
}

func (o *probationOracle) evalHealthy() (bool, string) {
	if o.failed {
		return false, "failed before confirming"
	}
	o.confirmed = true
	return true, ""
}

func (o *probationOracle) evalWait() (bool, string) {
	if o.failed {
		return false, "failed before confirming"
	}
	return false, ""
}

func (o *probationOracle) evalTimeout() (bool, string) {
	if o.failed {
		return false, "failed before confirming"
	}
	if o.confirmed {
		return true, ""
	}
	o.failed = true
	return false, "did not confirm within 20s"
}

func TestRapidChildProbationRandomWalkInvariants(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	deadline := now.Add(20 * time.Second)
	pastDeadline := now.Add(-time.Second)

	rapid.Check(t, func(rt *rapid.T) {
		var tr ChildProbationTracker
		var oracle probationOracle
		totalAborts := 0
		steps := rapid.IntRange(1, 12).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			action := rapid.SampledFrom([]string{
				"confirm", "fail", "halt_eligible", "halt_ineligible",
				"eval_healthy", "eval_wait", "eval_timeout",
			}).Draw(rt, "action")
			switch action {
			case "confirm":
				got := tr.MarkConfirmed()
				want := !oracle.failed
				if got != want {
					rt.Fatalf("step %d MarkConfirmed = %v, want %v", step, got, want)
				}
				if want {
					oracle.confirmed = true
				}
			case "fail":
				reason := rapid.StringMatching(`[a-z ]{0,12}`).Draw(rt, "reason")
				got := tr.MarkFailed(reason)
				want := !oracle.confirmed && !oracle.failed
				if got != want {
					rt.Fatalf("step %d MarkFailed(%q) = %v, want %v", step, reason, got, want)
				}
				if want {
					oracle.failed = true
				}
			case "halt_eligible":
				var exitErr error
				if rapid.Bool().Draw(rt, "withErr") {
					exitErr = errors.New("exit status 1")
				}
				got := tr.ShouldHaltRespawn(true, "7", exitErr, 0, false, func() { totalAborts++ }, nil)
				want := oracle.shouldHaltEligible()
				if got != want {
					rt.Fatalf("step %d ShouldHaltRespawn eligible = %v, want %v", step, got, want)
				}
				if totalAborts != oracle.abortCalls {
					rt.Fatalf("step %d abortHold calls = %d, want %d", step, totalAborts, oracle.abortCalls)
				}
			case "halt_ineligible":
				ineligible := rapid.SampledFrom([]struct {
					canRollback    bool
					spec           string
					confirmedTotal int64
					hasBus         bool
				}{
					{false, "7", 0, false},
					{true, "", 0, false},
					{true, "x", 0, false},
					{true, "7:takeback", 0, false},
					{true, "7", 1, false},
					{true, "7", 0, true},
				}).Draw(rt, "ineligible")
				if tr.ShouldHaltRespawn(ineligible.canRollback, ineligible.spec, errors.New("exit 1"),
					ineligible.confirmedTotal, ineligible.hasBus, nil, nil) {
					rt.Fatalf("step %d ineligible ShouldHaltRespawn returned true for %+v", step, ineligible)
				}
			case "eval_healthy":
				gotConfirmed, gotWhy := tr.EvaluateConfirmStep(now, 7, deadline, true, true, false)
				wantConfirmed, wantWhy := oracle.evalHealthy()
				if gotConfirmed != wantConfirmed || (gotConfirmed && gotWhy != wantWhy) {
					rt.Fatalf("step %d healthy eval = (%v,%q), want (%v,%q)", step, gotConfirmed, gotWhy, wantConfirmed, wantWhy)
				}
			case "eval_wait":
				gotConfirmed, gotWhy := tr.EvaluateConfirmStep(now, 7, deadline,
					rapid.Bool().Draw(rt, "dbOK"), rapid.Bool().Draw(rt, "busOK"), true)
				wantConfirmed, _ := oracle.evalWait()
				if gotConfirmed != wantConfirmed {
					rt.Fatalf("step %d wait eval = (%v,%q), want confirmed=%v", step, gotConfirmed, gotWhy, wantConfirmed)
				}
				if !gotConfirmed && (gotWhy == "") == oracle.failed {
					rt.Fatalf("step %d wait eval reason %q disagrees with failed=%v", step, gotWhy, oracle.failed)
				}
			case "eval_timeout":
				gotConfirmed, gotWhy := tr.EvaluateConfirmStep(now, 7, pastDeadline,
					rapid.Bool().Draw(rt, "dbOK"), rapid.Bool().Draw(rt, "busOK"), true)
				wantConfirmed, wantWhy := oracle.evalTimeout()
				if gotConfirmed != wantConfirmed {
					rt.Fatalf("step %d timeout eval = (%v,%q), want (%v,%q)", step, gotConfirmed, gotWhy, wantConfirmed, wantWhy)
				}
				if !gotConfirmed && gotWhy == "" {
					rt.Fatalf("step %d timeout eval returned empty rollback reason", step)
				}
			}

			failed, reason := tr.Failed()
			confirmed := tr.Confirmed()
			if confirmed != oracle.confirmed || failed != oracle.failed {
				rt.Fatalf("step %d tracker state (confirmed=%v,failed=%v) != oracle (%v,%v)",
					step, confirmed, failed, oracle.confirmed, oracle.failed)
			}
			if confirmed && failed {
				rt.Fatalf("step %d tracker is both confirmed and failed", step)
			}
			if failed && strings.TrimSpace(reason) == "" {
				rt.Fatalf("step %d failed tracker has empty reason", step)
			}
			if wakeClosed := observeWakeClosed(&tr); wakeClosed != failed {
				rt.Fatalf("step %d wakeClosed=%v while failed=%v", step, wakeClosed, failed)
			}
			if oracle.abortCalls > 1 {
				rt.Fatalf("step %d abortHold called %d times, want at most 1", step, oracle.abortCalls)
			}
		}
	})
}

func TestRapidChildHandoverTimeoutOrdering(t *testing.T) {
	// Deterministic witnesses cover the canonical hierarchy and each invalid
	// boundary.
	counts := map[string]int{}
	mark := func(branch string) { counts[branch]++ }
	for _, tc := range []struct {
		name                   string
		hold, child, hub, edge time.Duration
		wantOK                 bool
	}{
		{"canonical", 15 * time.Second, 20 * time.Second, 2 * time.Minute, 3 * time.Minute, true},
		{"zero_hold", 0, 20 * time.Second, 2 * time.Minute, 3 * time.Minute, false},
		{"zero_child", 15 * time.Second, 0, 2 * time.Minute, 3 * time.Minute, false},
		{"zero_hub", 15 * time.Second, 20 * time.Second, 0, 3 * time.Minute, false},
		{"zero_edge", 15 * time.Second, 20 * time.Second, 2 * time.Minute, 0, false},
		{"negative", -time.Second, 20 * time.Second, 2 * time.Minute, 3 * time.Minute, false},
		{"hold_equals_child", 20 * time.Second, 20 * time.Second, 2 * time.Minute, 3 * time.Minute, false},
		{"child_after_hub", 15 * time.Second, 3 * time.Minute, 2 * time.Minute, 4 * time.Minute, false},
		{"hub_after_edge", 15 * time.Second, 20 * time.Second, 4 * time.Minute, 3 * time.Minute, false},
	} {
		err := ValidateChildHandoverTimeouts(tc.hold, tc.child, tc.hub, tc.edge)
		if (err == nil) != tc.wantOK {
			t.Fatalf("%s: ValidateChildHandoverTimeouts error = %v, wantOK=%v", tc.name, err, tc.wantOK)
		}
		if err != nil && !errors.Is(err, ErrInvalidHandoverTimeouts) {
			t.Fatalf("%s: error %v does not wrap ErrInvalidHandoverTimeouts", tc.name, err)
		}
		if tc.wantOK {
			got, err := NewChildHandoverTimeouts(tc.hold, tc.child, tc.hub, tc.edge)
			if err != nil || got.Hold() != tc.hold || got.ChildConfirm() != tc.child ||
				got.HubConfirm() != tc.hub || got.EdgeConfirm() != tc.edge {
				t.Fatalf("%s: NewChildHandoverTimeouts = (%+v, %v)", tc.name, got, err)
			}
			mark("timeouts_valid")
		} else {
			mark("timeouts_invalid")
		}
	}
	if def := DefaultChildHandoverTimeouts(); def.Hold() != DefaultChildHandoverHold ||
		def.ChildConfirm() != DefaultChildHandoverConfirmWait ||
		def.HubConfirm() != DefaultHubUpdateConfirmIn || def.EdgeConfirm() != DefaultEdgeConfirmWait {
		t.Fatalf("DefaultChildHandoverTimeouts = %+v", def)
	}
	mark("timeouts_default")
	requireWitnessCoverage(t, "timeouts", counts)

	choices := []time.Duration{
		-time.Second, 0, time.Second, 15 * time.Second, 20 * time.Second,
		2 * time.Minute, 3 * time.Minute, 4 * time.Minute,
	}
	rapid.Check(t, func(rt *rapid.T) {
		hold := rapid.SampledFrom(choices).Draw(rt, "hold")
		child := rapid.SampledFrom(choices).Draw(rt, "child")
		hub := rapid.SampledFrom(choices).Draw(rt, "hub")
		edge := rapid.SampledFrom(choices).Draw(rt, "edge")
		err := ValidateChildHandoverTimeouts(hold, child, hub, edge)
		wantOK := hold > 0 && child > 0 && hub > 0 && edge > 0 &&
			hold < child && child < hub && hub < edge
		if (err == nil) != wantOK {
			rt.Fatalf("ValidateChildHandoverTimeouts(%s,%s,%s,%s) err=%v, wantOK=%v",
				hold, child, hub, edge, err, wantOK)
		}
		if err != nil && !errors.Is(err, ErrInvalidHandoverTimeouts) {
			rt.Fatalf("invalid timeouts error %v does not wrap ErrInvalidHandoverTimeouts", err)
		}
		got, ctorErr := NewChildHandoverTimeouts(hold, child, hub, edge)
		if (ctorErr == nil) != wantOK {
			rt.Fatalf("NewChildHandoverTimeouts(%s,%s,%s,%s) err=%v, wantOK=%v",
				hold, child, hub, edge, ctorErr, wantOK)
		}
		if wantOK && (got.Hold() != hold || got.ChildConfirm() != child || got.HubConfirm() != hub || got.EdgeConfirm() != edge) {
			rt.Fatalf("NewChildHandoverTimeouts lost a budget: %+v", got)
		}
	})
}

func TestRapidChildHandoverEnvSpecs(t *testing.T) {
	t.Setenv(assistantwire.EnvHotHandover, "on")
	counts := map[string]int{}
	mark := func(branch string) { counts[branch]++ }

	if got := ChildHandoverEnv(0, false); got != "" {
		t.Fatalf("ChildHandoverEnv(0) = %q, want empty", got)
	}
	mark("env_gen_zero")
	if got := ChildHandoverEnv(-1, true); got != "" {
		t.Fatalf("ChildHandoverEnv(-1) = %q, want empty", got)
	}
	mark("env_gen_negative")
	if got := ChildHandoverEnv(7, false); got != "7" {
		t.Fatalf("ChildHandoverEnv(7,false) = %q, want 7", got)
	}
	mark("env_gen_positive")
	if got := ChildHandoverEnv(7, true); got != "7:takeback" {
		t.Fatalf("ChildHandoverEnv(7,true) = %q, want 7:takeback", got)
	}
	mark("env_gen_takeback")

	t.Setenv(assistantwire.EnvManagerHandover, "9:takeback")
	gen, takeback, ok := InheritedChildHandoverSpec()
	if !ok || gen != 9 || !takeback {
		t.Fatalf("InheritedChildHandoverSpec = (%d,%v,%v), want (9,true,true)", gen, takeback, ok)
	}
	mark("inherited_spec")
	t.Setenv(assistantwire.EnvManagerHandover, "bogus")
	if _, _, ok := InheritedChildHandoverSpec(); ok {
		t.Fatal("InheritedChildHandoverSpec accepted bogus spec")
	}
	mark("inherited_bogus")
	requireWitnessCoverage(t, "env specs", counts)

	baseEnvs := [][]string{
		nil,
		{"PATH=/bin", "HOME=/tmp"},
		{"PERSONA_MANAGER_HANDOVER=3", "PATH=/bin"},
		{"PERSONA_MANAGER_HANDOVER=3", "PERSONA_MANAGER_HANDOVER=4:takeback", "HOME=/tmp"},
	}
	for _, base := range baseEnvs {
		env := WithChildHandoverEnv(append([]string(nil), base...), "11")
		found := 0
		for _, kv := range env {
			if strings.HasPrefix(kv, assistantwire.EnvManagerHandover+"=") {
				found++
				if kv != assistantwire.EnvManagerHandover+"=11" {
					t.Fatalf("WithChildHandoverEnv spec = %q, want 11", kv)
				}
			}
		}
		if found != 1 {
			t.Fatalf("WithChildHandoverEnv produced %d handover entries in %v", found, env)
		}
		stripped := WithChildHandoverEnv(env, "")
		for _, kv := range stripped {
			if strings.HasPrefix(kv, assistantwire.EnvManagerHandover+"=") {
				t.Fatalf("WithChildHandoverEnv empty spec left %q", kv)
			}
		}
	}

	rapid.Check(t, func(rt *rapid.T) {
		gen := rapid.Int64Range(-2, 1<<20).Draw(rt, "gen")
		takeback := rapid.Bool().Draw(rt, "takeback")
		spec := ChildHandoverEnv(gen, takeback)
		wantEmpty := gen <= 0
		if (spec == "") != wantEmpty {
			rt.Fatalf("ChildHandoverEnv(%d,%v) = %q, wantEmpty=%v", gen, takeback, spec, wantEmpty)
		}
		parsedGen, parsedTakeback, ok := assistantwire.ParseHandoverSpec(spec)
		if wantEmpty {
			if ok {
				rt.Fatalf("empty spec for gen=%d parsed as ok", gen)
			}
		} else if !ok || parsedGen != gen || parsedTakeback != takeback {
			rt.Fatalf("spec %q parsed as (%d,%v,%v), want (%d,%v,true)", spec, parsedGen, parsedTakeback, ok, gen, takeback)
		}

		env := []string{"PATH=/bin", assistantwire.EnvManagerHandover + "=99"}
		updated := WithChildHandoverEnv(env, spec)
		if len(updated) != 2 && !wantEmpty {
			rt.Fatalf("WithChildHandoverEnv appended duplicate entries: %v", updated)
		}
		found := 0
		for _, kv := range updated {
			if strings.HasPrefix(kv, assistantwire.EnvManagerHandover+"=") {
				found++
				if kv != assistantwire.EnvManagerHandover+"="+spec {
					rt.Fatalf("WithChildHandoverEnv entry = %q, want spec %q", kv, spec)
				}
			}
		}
		wantEntries := 1
		if wantEmpty {
			wantEntries = 0
		}
		if found != wantEntries {
			rt.Fatalf("WithChildHandoverEnv entries = %d, want %d: %v", found, wantEntries, updated)
		}
		if wantEmpty && len(updated) != 1 {
			rt.Fatalf("WithChildHandoverEnv empty spec did not strip inherited value: %v", updated)
		}
	})
}
