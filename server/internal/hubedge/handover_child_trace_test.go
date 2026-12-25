//go:build unix

package hubedge

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// convergenceState is the closed TLA state vocabulary of
// spec/formal/convergence/ChildHandover.tla. Every field is projected from a
// real ChildProbationTracker observation or from the return value of a real
// exported method call; no field is synthesized by a shadow model.
type convergenceState struct {
	Confirmed   bool   `json:"confirmed"`
	Failed      bool   `json:"failed"`
	WakeClosed  bool   `json:"wakeClosed"`
	AbortCalls  int    `json:"abortCalls"`
	LastConfirm string `json:"lastConfirm"`
	LastFail    string `json:"lastFail"`
	LastHalt    string `json:"lastHalt"`
	LastEval    string `json:"lastEval"`
	LastWake    string `json:"lastWake"`
}

type convergenceRecord struct {
	Scenario string           `json:"scenario"`
	Seq      int              `json:"seq"`
	Actions  []string         `json:"actions"`
	State    convergenceState `json:"state"`
}

type convergenceRecorder struct {
	scenario    string
	tr          ChildProbationTracker
	abortCalls  int
	lastConfirm string
	lastFail    string
	lastHalt    string
	lastEval    string
	lastWake    string
	rows        []convergenceRecord
	seenActions map[string]bool
}

func boolWord(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

// observeWakeClosed reads the real Wake channel without blocking: closed after
// a recorded failure, open while pending or confirmed.
func observeWakeClosed(tr *ChildProbationTracker) bool {
	ch := tr.WakeIf(true)
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func newConvergenceRecorder(name string) *convergenceRecorder {
	r := &convergenceRecorder{
		scenario:    name,
		lastConfirm: "none",
		lastFail:    "none",
		lastHalt:    "none",
		lastEval:    "none",
		lastWake:    "none",
		seenActions: map[string]bool{},
	}
	r.record()
	return r
}

func (r *convergenceRecorder) state() convergenceState {
	failed, _ := r.tr.Failed()
	return convergenceState{
		Confirmed:   r.tr.Confirmed(),
		Failed:      failed,
		WakeClosed:  observeWakeClosed(&r.tr),
		AbortCalls:  r.abortCalls,
		LastConfirm: r.lastConfirm,
		LastFail:    r.lastFail,
		LastHalt:    r.lastHalt,
		LastEval:    r.lastEval,
		LastWake:    r.lastWake,
	}
}

func (r *convergenceRecorder) record(actions ...string) {
	rowActions := make([]string, len(actions))
	copy(rowActions, actions)
	for _, action := range actions {
		r.seenActions[action] = true
	}
	r.rows = append(r.rows, convergenceRecord{
		Scenario: r.scenario,
		Seq:      len(r.rows),
		Actions:  rowActions,
		State:    r.state(),
	})
}

func evalWord(confirmed bool, rollbackReason string) string {
	if confirmed {
		return "confirmed"
	}
	if rollbackReason != "" {
		return "rollback"
	}
	return "wait"
}

func (r *convergenceRecorder) confirm() bool {
	ok := r.tr.MarkConfirmed()
	r.lastConfirm = boolWord(ok)
	r.record("ConfirmCall")
	return ok
}

func (r *convergenceRecorder) fail(reason string) bool {
	ok := r.tr.MarkFailed(reason)
	r.lastFail = boolWord(ok)
	r.record("FailCall")
	return ok
}

func (r *convergenceRecorder) wake() bool {
	closed := observeWakeClosed(&r.tr)
	if closed {
		r.lastWake = "closed"
	} else {
		r.lastWake = "open"
	}
	r.record("WakeCall")
	return closed
}

func (r *convergenceRecorder) haltEligible() bool {
	halted := r.tr.ShouldHaltRespawn(true, "7", errors.New("exit status 1"), 0, false, func() {
		r.abortCalls++
	}, nil)
	r.lastHalt = boolWord(halted)
	r.record("HaltEligible")
	return halted
}

func (r *convergenceRecorder) haltRepeat() bool {
	halted := r.tr.ShouldHaltRespawn(true, "7", errors.New("exit status 1"), 0, false, func() {
		r.abortCalls++
	}, nil)
	r.lastHalt = boolWord(halted)
	r.record("HaltRepeat")
	return halted
}

func (r *convergenceRecorder) haltIneligible(canRollback bool, spec string, confirmedTotal int64, hasBusConn bool) bool {
	halted := r.tr.ShouldHaltRespawn(canRollback, spec, errors.New("exit status 1"), confirmedTotal, hasBusConn, func() {
		r.abortCalls++
	}, nil)
	r.lastHalt = boolWord(halted)
	r.record("HaltIneligible")
	return halted
}

func (r *convergenceRecorder) evaluate(
	action string,
	now, deadline time.Time,
	dbOK, busConnected, holding bool,
) (bool, string) {
	confirmed, reason := r.tr.EvaluateConfirmStep(now, 7, deadline, dbOK, busConnected, holding)
	r.lastEval = evalWord(confirmed, reason)
	r.record(action)
	return confirmed, reason
}

func (r *convergenceRecorder) evalHealthy(now time.Time) (bool, string) {
	return r.evaluate("EvalHealthy", now, now.Add(20*time.Second), true, true, false)
}

func (r *convergenceRecorder) evalHealthyAtDeadline(now time.Time) (bool, string) {
	return r.evaluate("EvalHealthy", now, now, true, true, false)
}

func (r *convergenceRecorder) evalWait(now time.Time, dbOK, busConnected, holding bool) (bool, string) {
	return r.evaluate("EvalWait", now, now.Add(20*time.Second), dbOK, busConnected, holding)
}

func (r *convergenceRecorder) evalTimeout(now time.Time, dbOK, busConnected, holding bool) (bool, string) {
	return r.evaluate("EvalTimeout", now, now.Add(-time.Second), dbOK, busConnected, holding)
}

var convergenceRequiredActions = []string{
	"ConfirmCall",
	"FailCall",
	"WakeCall",
	"HaltEligible",
	"HaltRepeat",
	"HaltIneligible",
	"EvalHealthy",
	"EvalWait",
	"EvalTimeout",
}

// TestConvergenceChildProbationTraceExport drives deterministic scenarios
// through the real ChildProbationTracker and records a JSONL checkpoint per
// real production call. Setting PERSONA_CONVERGENCE_TRACE_DIR writes one
// <scenario>.jsonl file per scenario; otherwise nothing is written.
func TestConvergenceChildProbationTraceExport(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	scenarios := []struct {
		name string
		run  func(t *testing.T) *convergenceRecorder
	}{
		{
			name: "confirm_wake_and_timeout_stays_confirmed",
			run: func(t *testing.T) *convergenceRecorder {
				r := newConvergenceRecorder("confirm_wake_and_timeout_stays_confirmed")
				confirmed, reason := r.evalHealthy(now)
				if !confirmed || reason != "" {
					t.Fatalf("healthy evaluation = (%v, %q), want confirmed", confirmed, reason)
				}
				if !r.confirm() {
					t.Fatal("MarkConfirmed after healthy confirmation = false, want true")
				}
				if r.wake() {
					t.Fatal("Wake channel after confirmation must stay open")
				}
				if r.haltEligible() {
					t.Fatal("ShouldHaltRespawn after confirmation must return false")
				}
				if r.abortCalls != 0 {
					t.Fatalf("abortHold called %d times after confirmation, want 0", r.abortCalls)
				}
				// Deadline reached while holding: confirmed tracker stays confirmed.
				confirmed, reason = r.evalTimeout(now, true, true, true)
				if !confirmed || reason != "" {
					t.Fatalf("timeout evaluation after confirmation = (%v, %q), want confirmed", confirmed, reason)
				}
				if r.haltIneligible(false, "7", 0, false) {
					t.Fatal("ineligible ShouldHaltRespawn must return false")
				}
				return r
			},
		},
		{
			name: "fail_before_confirm_then_repeat_halt",
			run: func(t *testing.T) *convergenceRecorder {
				r := newConvergenceRecorder("fail_before_confirm_then_repeat_halt")
				if !r.fail("restore failed") {
					t.Fatal("MarkFailed on pending tracker = false, want true")
				}
				if r.confirm() {
					t.Fatal("MarkConfirmed after failure = true, want false")
				}
				confirmed, reason := r.evalHealthy(now)
				if confirmed || reason == "" {
					t.Fatalf("healthy evaluation after failure = (%v, %q), want rollback reason", confirmed, reason)
				}
				confirmed, reason = r.evalWait(now, false, true, false)
				if confirmed || reason == "" {
					t.Fatalf("unhealthy evaluation after failure = (%v, %q), want rollback reason", confirmed, reason)
				}
				if !r.haltRepeat() {
					t.Fatal("ShouldHaltRespawn after failure = false, want true")
				}
				if r.abortCalls != 0 {
					t.Fatalf("abortHold called %d times on repeat halt, want 0", r.abortCalls)
				}
				if !r.wake() {
					t.Fatal("Wake channel after failure must be closed")
				}
				if r.haltIneligible(true, "7:takeback", 0, false) {
					t.Fatal("takeback ShouldHaltRespawn must return false")
				}
				return r
			},
		},
		{
			name: "halt_eligible_fails_and_aborts_once",
			run: func(t *testing.T) *convergenceRecorder {
				r := newConvergenceRecorder("halt_eligible_fails_and_aborts_once")
				if !r.haltEligible() {
					t.Fatal("eligible ShouldHaltRespawn on pending tracker = false, want true")
				}
				if r.abortCalls != 1 {
					t.Fatalf("abortHold called %d times on first halt, want 1", r.abortCalls)
				}
				if !r.haltRepeat() {
					t.Fatal("repeated ShouldHaltRespawn after failure = false, want true")
				}
				if r.abortCalls != 1 {
					t.Fatalf("abortHold called %d times after repeat halt, want 1", r.abortCalls)
				}
				if !r.wake() {
					t.Fatal("Wake channel after eligible halt failure must be closed")
				}
				if r.haltIneligible(true, "7", 1, false) {
					t.Fatal("ShouldHaltRespawn with confirmation evidence must return false")
				}
				return r
			},
		},
		{
			name: "timeout_fails_closed",
			run: func(t *testing.T) *convergenceRecorder {
				r := newConvergenceRecorder("timeout_fails_closed")
				confirmed, reason := r.evalWait(now, true, true, true)
				if confirmed || reason != "" {
					t.Fatalf("holding evaluation before deadline = (%v, %q), want wait", confirmed, reason)
				}
				confirmed, reason = r.evalTimeout(now, true, true, true)
				if confirmed || reason == "" {
					t.Fatalf("timeout evaluation = (%v, %q), want rollback reason", confirmed, reason)
				}
				if !r.wake() {
					t.Fatal("Wake channel after timeout failure must be closed")
				}
				if !r.haltRepeat() {
					t.Fatal("ShouldHaltRespawn after timeout failure = false, want true")
				}
				if r.abortCalls != 0 {
					t.Fatalf("abortHold called %d times after timeout failure, want 0", r.abortCalls)
				}
				if r.confirm() {
					t.Fatal("MarkConfirmed after timeout failure = true, want false")
				}
				confirmed, reason = r.evalWait(now, false, false, false)
				if confirmed || reason == "" {
					t.Fatalf("unhealthy evaluation after timeout = (%v, %q), want rollback reason", confirmed, reason)
				}
				return r
			},
		},
		{
			name: "halt_ineligible_and_wake_open",
			run: func(t *testing.T) *convergenceRecorder {
				r := newConvergenceRecorder("halt_ineligible_and_wake_open")
				if r.wake() {
					t.Fatal("Wake channel on pending tracker must be open")
				}
				if r.haltIneligible(false, "7", 0, false) {
					t.Fatal("ShouldHaltRespawn without rollback capability must return false")
				}
				if r.haltIneligible(true, "", 0, false) {
					t.Fatal("ShouldHaltRespawn with empty spec must return false")
				}
				if r.haltIneligible(true, "7", 0, true) {
					t.Fatal("ShouldHaltRespawn with bus connection must return false")
				}
				if r.abortCalls != 0 {
					t.Fatalf("abortHold called %d times on ineligible calls, want 0", r.abortCalls)
				}
				return r
			},
		},
		{
			name: "healthy_at_deadline_confirms",
			run: func(t *testing.T) *convergenceRecorder {
				r := newConvergenceRecorder("healthy_at_deadline_confirms")
				confirmed, reason := r.evalHealthyAtDeadline(now)
				if !confirmed || reason != "" {
					t.Fatalf("healthy evaluation at deadline = (%v, %q), want confirmed", confirmed, reason)
				}
				return r
			},
		},
	}

	seen := map[string]bool{}
	all := make([]*convergenceRecorder, 0, len(scenarios))
	for _, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) {
			r := scenario.run(t)
			if len(r.rows) < 2 {
				t.Fatalf("scenario %s recorded %d checkpoints, want at least 2", scenario.name, len(r.rows))
			}
			for action := range r.seenActions {
				seen[action] = true
			}
			all = append(all, r)
		})
	}
	for _, action := range convergenceRequiredActions {
		if !seen[action] {
			t.Fatalf("trace scenarios never exercised modeled action %s", action)
		}
	}

	outDir := os.Getenv("PERSONA_CONVERGENCE_TRACE_DIR")
	if outDir == "" {
		return
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatalf("create trace output dir: %v", err)
	}
	for _, r := range all {
		var data []byte
		for _, row := range r.rows {
			line, err := json.Marshal(row)
			if err != nil {
				t.Fatalf("marshal trace row: %v", err)
			}
			data = append(data, line...)
			data = append(data, '\n')
		}
		path := filepath.Join(outDir, r.scenario+".jsonl")
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatalf("write trace %s: %v", path, err)
		}
	}
}
