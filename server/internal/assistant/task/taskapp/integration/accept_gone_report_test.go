package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Shown says a machine marked listPending reconnected and has not listed its sessions yet (a grace window).
func (d *reopenDeadlockDevices) Shown(id string) (devices.Shown, bool) {
	shown, ok := d.settleIntegrationDevices.Shown(id)
	if pending, _ := d.hub2.listPending.Load(id); pending == true {
		shown.Until = time.Now().Add(time.Minute)
	}
	return shown, ok
}

// unreadWorkerEnv is a reviewed task whose only worker's transcript can no longer be read (readErr). followUp: the worker
// reported a follow-up round done first (the stopped-worker check settles that round without the transcript only when
// the session is gone). listed nil: its computer, box, no longer lists the session; otherwise box lists it as that row.
func unreadWorkerEnv(t *testing.T, followUp bool, readErr error, listed func(sid string) proto.Session) unconfirmedRecoveryEnv {
	t.Helper()
	e := setupReviewedListOnlyEnv(t)
	if followUp {
		e.s.TurnStarted(t.Context(), assistant.SessionRef{MachineID: "box", SessionID: e.sid})
		if _, err := runAgentToolOn(t, e.s, "box", e.sid, "report_to_supervisor", map[string]any{"kind": "done", "text": "Follow-up done", "phase": "done"}); err != nil {
			t.Fatalf("report_to_supervisor: %v", err)
		}
	}
	e.setReadFailure(true, readErr)
	row := boxSession("other001", proto.StatusIdle, proto.StateIdle, 1, time.Now().UTC(), nil) // the list box sends: without the worker
	if listed != nil {
		row = listed(e.sid) // or with it
	}
	setBoxSessions(e.s, e.hub, row)
	e.canary.drain(t, e.s, e.hub, row)
	return e
}

// transcriptNotFound is what a node answers session.items for a transcript it does not have (node.go, transcript_files.go).
var transcriptNotFound = &rpc.Error{Code: "not_found", Message: "transcript not found"}

// goneWorkerEnv: the worker's session is gone from box, and box answers not_found for its transcript.
func goneWorkerEnv(t *testing.T) unconfirmedRecoveryEnv {
	return unreadWorkerEnv(t, true, transcriptNotFound, nil)
}

// listedRow is the worker's idle row as box lists it; readable says whether it says its transcript can be read.
func listedRow(readable bool) func(string) proto.Session {
	return func(sid string) proto.Session {
		row := boxSession(sid, proto.StatusIdle, proto.StateIdle, 13, time.Now().UTC(), nil)
		row.Capabilities = &proto.SessionCapabilities{Read: readable, Send: true}
		return row
	}
}

// wantSkippedNote: the acceptance's answer and its stored review say, in one sentence and without the session's id,
// that the worker's report was not read and why.
func (e unconfirmedRecoveryEnv) wantSkippedNote(t *testing.T, out, why string) {
	t.Helper()
	if !strings.Contains(out, "was not read because "+why) || !strings.Contains(out, "on box") || strings.Contains(out, e.sid) {
		t.Fatalf("the answer does not say whose report was not read and why (%s): %s", why, out)
	}
	if verdict, detail := e.lastStoredReview(t); verdict != "accepted" || !strings.Contains(detail, "was not read because "+why) || strings.Contains(detail, e.sid) {
		t.Fatalf("the stored review does not say it: %s %q", verdict, detail)
	}
}

func (e unconfirmedRecoveryEnv) acceptAnswer(t *testing.T, within time.Duration) (string, error) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		out, err := runToolOn(t, e.s, "server", "main0001", "task_review", map[string]any{
			"todo_id": e.id, "verdict": "accepted", "note": "Verified the delivery", "checks": acceptChecks(),
		})
		if err == nil || time.Now().After(deadline) {
			return out, err
		}
		pollUntilWindow(200*time.Millisecond, func() bool { return false })
	}
}

// lastStoredReview is the task's latest review as the manager database keeps it.
func (e unconfirmedRecoveryEnv) lastStoredReview(t *testing.T) (verdict, evidenceDetail string) {
	t.Helper()
	rows, err := e.db.ListTodoSupervision(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.TodoID != e.id {
			continue
		}
		var reviews []struct {
			Verdict        string `json:"verdict"`
			EvidenceDetail string `json:"evidence_detail"`
		}
		if err := json.Unmarshal(r.Reviews, &reviews); err != nil {
			t.Fatalf("reviews %s: %v", r.Reviews, err)
		}
		if len(reviews) == 0 {
			return "", ""
		}
		return reviews[len(reviews)-1].Verdict, reviews[len(reviews)-1].EvidenceDetail
	}
	t.Fatalf("no ledger for %s", e.id)
	return "", ""
}

// A worker's final report is passed over only when its computer, connected with its session list complete, shows there
// is no report to read: the session is gone, or its runtime keeps no transcript. The acceptance then says whose report
// was not read and why, in its answer and in the stored review. Anything else refuses, naming the worker and its
// computer: the report might still be read.
func TestAcceptanceWithAWorkerWhoseSessionIsGone(t *testing.T) {
	t.Run("gone: accepted, saying whose report was not read", func(t *testing.T) {
		e := goneWorkerEnv(t)
		out, err := e.acceptAnswer(t, 20*time.Second)
		if err != nil {
			t.Fatalf("a gone worker's report held the acceptance: %v", err)
		}
		e.wantSkippedNote(t, out, "its session no longer exists")
	})
	for name, env := range map[string]func(*testing.T) unconfirmedRecoveryEnv{
		"listed, says it cannot be read": func(t *testing.T) unconfirmedRecoveryEnv { return unreadWorkerEnv(t, false, nil, listedRow(false)) },
		"listed, its transcript is not_found": func(t *testing.T) unconfirmedRecoveryEnv {
			return unreadWorkerEnv(t, false, transcriptNotFound, listedRow(true))
		},
	} {
		t.Run("no transcript ("+name+"): accepted, saying whose report was not read", func(t *testing.T) {
			e := env(t)
			out, err := e.acceptAnswer(t, 20*time.Second)
			if err != nil {
				t.Fatalf("a worker without a transcript held the acceptance: %v", err)
			}
			e.wantSkippedNote(t, out, "its runtime keeps no transcript")
		})
	}
	// Its round already judged: the stopped-worker check, which this sorting does not change, reads only not_found as gone.
	t.Run("gone, the node says session_gone: accepted, saying whose report was not read", func(t *testing.T) {
		e := unreadWorkerEnv(t, false, &rpc.Error{Code: "session_gone", Message: "session gone"}, nil)
		out, err := e.acceptAnswer(t, 20*time.Second)
		if err != nil {
			t.Fatalf("a session the node says is gone held the acceptance: %v", err)
		}
		e.wantSkippedNote(t, out, "its session no longer exists")
	})
	t.Run("too large to read: refused, saying that trying again will not help", func(t *testing.T) {
		e := unreadWorkerEnv(t, false, &rpc.Error{Code: "transcript_too_large", Message: "transcript too large"}, listedRow(true))
		_, err := e.acceptAnswer(t, 3*time.Second)
		if err == nil || !strings.Contains(err.Error(), "is too large to read") || !strings.Contains(err.Error(), "will not read it") || !strings.Contains(err.Error(), "user_check or outcome cannot") {
			t.Fatalf("a report too large to read was not refused as one: %v", err)
		}
	})
	t.Run("no longer listed, an ordinary read error: refused, naming the worker and the computer", func(t *testing.T) {
		e := unreadWorkerEnv(t, false, nil, nil)
		_, err := e.acceptAnswer(t, 3*time.Second)
		if err == nil || !strings.Contains(err.Error(), "on box") || !strings.Contains(err.Error(), "could not be read in full") {
			t.Fatalf("accepted past a report that might still be read: %v", err)
		}
	})
	t.Run("listed and readable, the read failed this time: refused, naming the worker and the computer", func(t *testing.T) {
		e := unreadWorkerEnv(t, false, nil, listedRow(true))
		_, err := e.acceptAnswer(t, 3*time.Second)
		if err == nil || !strings.Contains(err.Error(), "on box") || !strings.Contains(err.Error(), "could not be read in full") {
			t.Fatalf("accepted past a report that might still be read: %v", err)
		}
		if verdict, _ := e.lastStoredReview(t); verdict == "accepted" {
			t.Fatal("a refused acceptance was stored")
		}
	})
	t.Run("its computer has not listed its sessions yet: refused, naming the worker and the computer", func(t *testing.T) {
		e := goneWorkerEnv(t)
		e.hub.listPending.Store("box", true)
		_, err := e.acceptAnswer(t, 3*time.Second)
		if err == nil || !strings.Contains(err.Error(), "box") {
			t.Fatalf("accepted while box's session list was not complete: %v", err)
		}
		if verdict, _ := e.lastStoredReview(t); verdict == "accepted" {
			t.Fatal("a refused acceptance was stored")
		}
		e.hub.listPending.Delete("box")
		if _, err := e.acceptAnswer(t, 20*time.Second); err != nil {
			t.Fatalf("still refused once box listed its sessions: %v", err)
		}
	})
	t.Run("one gone, one away: refused for the away one only", func(t *testing.T) {
		e := goneWorkerEnv(t)
		child := "01a27901-gone-box2"
		linkSpawnedChild(t, e.s, e.id, "box2", child, "Remote child", "box/"+e.sid)
		e.hub.setItems(child, closedCodexItems(time.Now().UTC(), "gone-box2-end", "Remote child finished.")...)
		e.hub.startMu.Lock()
		e.hub.failItemsFor[child] = true
		e.hub.startMu.Unlock()
		e.hub.setMachineErr("box2", errors.New("node box2 disconnected"))
		_, err := e.acceptAnswer(t, 3*time.Second)
		if err == nil || !strings.Contains(err.Error(), "box2") {
			t.Fatalf("accepted while box2 was away: %v", err)
		}
		if msg := err.Error(); strings.Count(msg, "the agent ") > 1 || strings.Contains(msg, "no longer exists") || strings.Contains(msg, " on box,") || strings.HasSuffix(msg, " on box") {
			t.Fatalf("the refusal named the gone worker too: %v", err)
		}
	})
}
