package taskworkspace

import (
	"encoding/json"
	"testing"
	"time"
)

func TestReclaimDeadLetter(t *testing.T) {
	closed := time.Now().UTC()
	r := Record{State: "ready", ReclaimError: Failure("inspection_failed", ReclaimMethod, "op", "repo", "checkout")}
	r.ReclaimError.Reason = "output_limit"
	for i := 1; i <= reclaimFailureLimit; i++ {
		r.trackReclaimResult(closed)
		if r.ReclaimPaused(closed) != (i == reclaimFailureLimit) {
			t.Fatalf("attempt %d", i)
		}
	}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var saved Record
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	if !saved.ReclaimPaused(closed) || saved.ReclaimError.Path != "checkout" || saved.ReclaimError.Reason != "output_limit" || saved.State != "ready" {
		t.Fatalf("lost diagnostic: %s", data)
	}
	saved.ReclaimClaim = &ReclaimClaim{Attempt: 1}
	if saved.ReclaimPaused(closed) {
		t.Fatal("pending claim must reconcile")
	}
	saved.ReclaimClaim = nil
	next := closed.Add(time.Hour)
	if saved.ReclaimPaused(next) {
		t.Fatal("new completion paused")
	}
	saved.trackReclaimResult(next)
	if saved.ReclaimFailures.Count != 1 {
		t.Fatal(saved.ReclaimFailures)
	}
	saved.ReclaimError = nil
	saved.trackReclaimResult(next)
	if saved.ReclaimFailures != nil {
		t.Fatal("success retained failures")
	}
}

func TestReclaimTemporaryRefusalsNeverPause(t *testing.T) {
	closed := time.Now().UTC()
	for _, code := range []string{"node_unavailable", "unsupported", "worktree_in_use", "operation_unknown", "operation_busy", "worktree_busy_process", "worktree_terminal_open", "upstream_unavailable", "git_operation_in_progress", "inspection_failed"} {
		r := Record{ReclaimError: Failure(code, ReclaimMethod, "op", "repo", "checkout")}
		r.ReclaimError.Reason = "timeout"
		for range reclaimFailureLimit + 2 {
			r.trackReclaimResult(closed)
		}
		if r.ReclaimFailures != nil || r.ReclaimPaused(closed) {
			t.Fatalf("temporary failure %s counted", code)
		}
	}
}

func TestPreClaimPermanentInspectFailureDeadLetters(t *testing.T) {
	closed := time.Now().UTC()
	for _, code := range []string{"workspace_drift", "identity_mismatch", "git_layout_mismatch", "not_found"} {
		t.Run(code, func(t *testing.T) {
			r := *testWorkspaceRecord("ready", nil, nil)
			reply := Record{Error: Failure(code, "inspect", r.OperationID, "repo", r.Plan.RootPath)}
			for i := 1; i <= reclaimFailureLimit; i++ {
				r.ApplyReclaimReply(closed, reply)
				if r.ReclaimClaim != nil {
					t.Fatalf("attempt %d: unexpected claim", i)
				}
				if r.ReclaimPaused(closed) != (i == reclaimFailureLimit) {
					t.Fatalf("attempt %d: paused=%v, failures=%+v", i, r.ReclaimPaused(closed), r.ReclaimFailures)
				}
			}
		})
	}
}
