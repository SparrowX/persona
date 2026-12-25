package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const restartPane = "w1:p1"

func TestMarkInterrupted(t *testing.T) {
	n, _ := testNode(t)
	n.boot.node = time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	before, after := n.boot.node.Add(-time.Hour), n.boot.node.Add(time.Hour)
	n.state.Sessions["cut-off"] = sessionState{Pane: "pane-1", StartedAt: before}
	n.state.Sessions["ended-on-its-own"] = sessionState{Pane: "pane-2", StartedAt: after}
	n.state.Sessions["no-pane"] = sessionState{StartedAt: before}
	n.state.Sessions["still-running"] = sessionState{Pane: "pane-3", StartedAt: before}
	rows := []proto.Session{
		{SessionID: "cut-off", Status: proto.StatusOffline}, {SessionID: "ended-on-its-own", Status: proto.StatusOffline},
		{SessionID: "no-pane", Status: proto.StatusOffline}, {SessionID: "still-running", Status: proto.StatusOffline},
		{SessionID: "unknown", Status: proto.StatusOffline},
	}
	n.markInterrupted(rows, map[string]bool{"still-running": true})
	want := map[string]string{"cut-off": proto.StatusInterrupted, "ended-on-its-own": proto.StatusOffline,
		"no-pane": proto.StatusOffline, "still-running": proto.StatusOffline, "unknown": proto.StatusOffline}
	for _, r := range rows {
		if r.Status != want[r.SessionID] {
			t.Errorf("%s: status %q, want %q", r.SessionID, r.Status, want[r.SessionID])
		}
	}
}

func TestMarkInterruptedLeavesRunningRows(t *testing.T) {
	n, _ := testNode(t)
	n.boot.node = time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	n.state.Sessions["busy"] = sessionState{Pane: "pane-1", StartedAt: n.boot.node.Add(-time.Hour)}
	rows := []proto.Session{{SessionID: "busy", Status: proto.StatusWorking}, {SessionID: "busy2", Status: proto.StatusBlocked}}
	n.markInterrupted(rows, nil)
	if rows[0].Status != proto.StatusWorking || rows[1].Status != proto.StatusBlocked {
		t.Fatalf("running rows kept their status: %v", rows)
	}
}

func TestMarkInterruptedRecordsARestartStop(t *testing.T) {
	n, _ := testNode(t)
	n.boot.node = time.Date(2026, 11, 19, 18, 12, 0, 0, time.UTC)
	started := n.boot.node.Add(-48 * time.Hour)
	n.state.Sessions["ran-until-restart"] = sessionState{Pane: "p1", StartedAt: started, RanAt: n.boot.node.Add(-3 * time.Minute).Unix()}
	n.state.Sessions["ran-long-before"] = sessionState{Pane: "p2", StartedAt: started, RanAt: n.boot.node.Add(-4 * time.Hour).Unix()}
	n.state.Sessions["user-stopped"] = sessionState{Pane: "p3", StartedAt: started, RanAt: n.boot.node.Add(-time.Minute).Unix(), StopCause: proto.StopUser}
	n.state.Sessions["never-seen"] = sessionState{Pane: "p4", StartedAt: started}
	rows := []proto.Session{
		{SessionID: "ran-until-restart", Status: proto.StatusOffline}, {SessionID: "ran-long-before", Status: proto.StatusOffline},
		{SessionID: "user-stopped", Status: proto.StatusOffline}, {SessionID: "never-seen", Status: proto.StatusOffline},
	}
	n.markInterrupted(rows, nil)
	want := map[string]proto.StopCause{"ran-until-restart": proto.StopRestart, "ran-long-before": proto.StopUnknown,
		"user-stopped": proto.StopUser, "never-seen": proto.StopUnknown}
	for id, cause := range want {
		if got := n.stopCause(id); got != cause {
			t.Errorf("%s: stop cause %q, want %q", id, got, cause)
		}
	}
	if ranUntilRestart(n.boot.node.Add(time.Minute).Unix(), n.boot.node) || ranUntilRestart(0, n.boot.node) || !ranUntilRestart(n.boot.node.Add(-restartWindow).Unix(), n.boot.node) {
		t.Fatal("ranUntilRestart")
	}
}

func TestRestartIsRecordedFromTheHubsCopy(t *testing.T) {
	old, _ := testNode(t)
	old.state.Sessions["cut-off"] = sessionState{Launcher: "claude", Cwd: "/work", Pane: "w1:p1", StartedAt: time.Now().Add(-2 * time.Hour)}
	old.recordRunning("cut-off")
	sent, _ := old.state.get("cut-off")
	if sent.RanAt == 0 {
		t.Fatal("recordRunning wrote no RanAt")
	}
	raw, err := json.Marshal(sent)
	if err != nil {
		t.Fatal(err)
	}
	var kept db.NodeSession
	if err := json.Unmarshal(raw, &kept); err != nil {
		t.Fatal(err)
	}
	raw, err = json.Marshal(map[string]db.NodeSession{"cut-off": kept})
	if err != nil {
		t.Fatal(err)
	}
	var loaded map[string]sessionState
	if err := json.Unmarshal(raw, &loaded); err != nil {
		t.Fatal(err)
	}
	n, _ := testNode(t)
	n.boot.node = time.Unix(sent.RanAt, 0).Add(2 * time.Minute)
	n.state.merge(loaded)
	rows := []proto.Session{{SessionID: "cut-off", Status: proto.StatusOffline}}
	n.markInterrupted(rows, nil)
	if rows[0].Status != proto.StatusInterrupted || n.stopCause("cut-off") != proto.StopRestart {
		t.Fatalf("after the hub's copy: status %s, cause %q (ran_at %d)", rows[0].Status, n.stopCause("cut-off"), loaded["cut-off"].RanAt)
	}
}

func TestRecordRunningKeepsRanAt(t *testing.T) {
	n, _ := testNode(t)
	old := time.Now().Add(-time.Hour).Unix()
	n.state.Sessions["s"] = sessionState{Pane: "p", RanAt: old, StopCause: proto.StopRestart}
	n.recordRunning("s")
	st, _ := n.state.get("s")
	if st.RanAt <= old || st.StopCause != proto.StopUnknown {
		t.Fatalf("after running: %+v", st)
	}
	first := st.RanAt
	n.recordRunning("s")
	if st, _ := n.state.get("s"); st.RanAt != first {
		t.Fatal("RanAt written again within ranAtEvery")
	}
	n.state.put("s", sessionState{Pane: "p"})
	if st, _ := n.state.get("s"); st.RanAt != first {
		t.Fatal("put dropped RanAt")
	}
}

func TestNoteResumeFailed(t *testing.T) {
	n, _ := testNode(t)
	for _, id := range []string{"gone", "fine", "maybe", "kept", "late", "plain"} {
		n.state.Sessions[id] = sessionState{Pane: "p"}
	}
	n.noteResumeFailed("gone", refusal(codexResumeRefused, "Codex could not find its session", nil))
	n.noteResumeFailed("fine", nil)
	n.noteResumeFailed("maybe", unconfirmedStart(errors.New("no answer from the pane")))
	n.noteResumeFailed("kept", withKeptTab(refusal(proto.CodeAgentStartStalled, "stalled", nil), "w1:p1", time.Now()))
	n.noteResumeFailed("late", context.DeadlineExceeded)
	n.noteResumeFailed("plain", errors.New("claude did not come up"))
	for _, id := range []string{"maybe", "kept", "late", "plain"} {
		if got := n.stopCause(id); got != proto.StopUnknown {
			t.Fatalf("%s: %q", id, got)
		}
	}
	if got := n.stopCause("gone"); got != proto.StopResumeFailed {
		t.Fatalf("gone: %q", got)
	}
	if got := n.stopCause("fine"); got != proto.StopUnknown {
		t.Fatalf("fine: %q", got)
	}
}

func TestMarkInterruptedSkipsCleanStops(t *testing.T) {
	n, _ := testNode(t)
	n.boot.node = time.Date(2026, 11, 5, 10, 0, 0, 0, time.UTC)
	before, recent, stale := n.boot.node.Add(-time.Hour), n.boot.node.Add(-2*time.Minute).Unix(), n.boot.node.Add(-3*time.Hour).Unix()
	cases := []struct {
		id     string
		st     sessionState
		status string
	}{
		{"task-done", sessionState{Pane: "p1", StartedAt: before, RanAt: recent, StopCause: proto.StopTaskCompleted}, proto.StatusOffline},
		{"clean-exit", sessionState{Pane: "p2", StartedAt: before, RanAt: recent, StopCause: proto.StopExit}, proto.StatusOffline},
		{"idle-stop", sessionState{Pane: "p3", StartedAt: before, RanAt: recent, StopCause: proto.StopIdle}, proto.StatusOffline},
		{"user-stop", sessionState{Pane: "p4", StartedAt: before, RanAt: recent, StopCause: proto.StopUser}, proto.StatusOffline},
		{"timeout-stop", sessionState{Pane: "p5", StartedAt: before, RanAt: recent, StopCause: proto.StopTimeout}, proto.StatusOffline},
		{"stale-ran", sessionState{Pane: "p6", StartedAt: before, RanAt: stale, StopCause: proto.StopUnknown}, proto.StatusOffline},
		{"stale-restart", sessionState{Pane: "p7", StartedAt: before, RanAt: stale, StopCause: proto.StopRestart}, proto.StatusOffline},
		{"restart-cut-off", sessionState{Pane: "p8", StartedAt: before, RanAt: recent, StopCause: proto.StopRestart}, proto.StatusInterrupted},
		{"unknown-cut-off", sessionState{Pane: "p9", StartedAt: before, StopCause: proto.StopUnknown}, proto.StatusInterrupted},
	}
	rows := make([]proto.Session, len(cases))
	for i, tc := range cases {
		n.state.Sessions[tc.id] = tc.st
		rows[i] = proto.Session{SessionID: tc.id, Status: proto.StatusOffline}
	}
	n.markInterrupted(rows, nil)
	for i, tc := range cases {
		if rows[i].Status != tc.status {
			t.Errorf("%s: status = %q, want %q", tc.id, rows[i].Status, tc.status)
		}
	}
}

func restartedNode(t *testing.T) (*Node, *fakeHerdr, string) {
	t.Helper()
	n, f, home := herdrNode(t)
	n.boot.node = time.Now().UTC()
	n.state.Sessions[sidA] = sessionState{Launcher: "claude", Cwd: home, Pane: restartPane,
		StartedAt: n.boot.node.Add(-2 * time.Hour), RanAt: n.boot.node.Add(-time.Minute).Unix()}
	bgTranscript(t, home, home, sidA, "deploy")
	return n, f, home
}

func herdrSilent(f *fakeHerdr) {
	for _, method := range []string{"session.snapshot", "agent.list"} {
		f.reply(method, herdrFail{Code: "unavailable", Message: "not ready"})
	}
}

func herdrShows(f *fakeHerdr, home string, detected bool) {
	var agents []any
	if detected {
		agents = []any{claudeAgent(sidA, proto.StatusWorking, restartPane, "w1:t1", "w1", home, "deploy")}
	}
	f.reply("session.snapshot", snapshot([]any{map[string]any{"workspace_id": "w1", "label": "repo", "number": 1}},
		[]any{map[string]any{"tab_id": "w1:t1", "workspace_id": "w1", "label": "deploy", "number": 1}}, agents,
		[]any{map[string]any{"pane_id": restartPane, "tab_id": "w1:t1", "workspace_id": "w1", "cwd": home}}))
}

func claudeInRestartPane(t *testing.T, home string) {
	t.Helper()
	writeOutsideClaude(t, home, sidA, "cli", "busy", nil, nil)
	old := paneEnvOfPID
	paneEnvOfPID = func(pid int) map[string]string {
		if pid == os.Getpid() {
			return map[string]string{herdrPaneEnv: restartPane}
		}
		return nil
	}
	t.Cleanup(func() { paneEnvOfPID = old })
}

func restartRow(t *testing.T, n *Node, list []proto.Session) proto.Session {
	t.Helper()
	s, ok := byID(list)[sidA]
	if !ok {
		t.Fatalf("session %s is not listed", sidA)
	}
	return s
}

func notInterrupted(t *testing.T, n *Node, list []proto.Session, when string) {
	t.Helper()
	if s := restartRow(t, n, list); s.Status == proto.StatusInterrupted {
		t.Errorf("%s: listed as interrupted", when)
	}
	if cause := n.stopCause(sidA); cause != proto.StopUnknown {
		t.Errorf("%s: stop cause %q recorded for an Agent nothing saw stop", when, cause)
	}
}

func TestRestartWaitsForThePanesHostBeforeMarkingInterrupted(t *testing.T) {
	n, f, home := restartedNode(t)
	herdrSilent(f)
	notInterrupted(t, n, cachedSessions(n), "a list before herdr was asked")
	notInterrupted(t, n, listSessions(t, n), "a list herdr did not answer")
	herdrShows(f, home, true)
	list := listSessions(t, n)
	notInterrupted(t, n, list, "once herdr answered")
	if s := restartRow(t, n, list); s.Status != proto.StatusWorking || s.PaneID != restartPane {
		t.Fatalf("once herdr answered: status %q in pane %q, want working in %s", s.Status, s.PaneID, restartPane)
	}
}

func TestRestartLeavesASessionItsProcessStillRuns(t *testing.T) {
	n, f, home := restartedNode(t)
	claudeInRestartPane(t, home)
	herdrShows(f, home, false)
	notInterrupted(t, n, listSessions(t, n), "herdr lists the pane without its claude")
	notInterrupted(t, n, cachedSessions(n), "the next list from the same answer")
}

func TestRestartStillMarksAnAgentThatStopped(t *testing.T) {
	n, f, _ := restartedNode(t)
	herdrSilent(f)
	notInterrupted(t, n, listSessions(t, n), "before herdr answered")
	f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
	if s := restartRow(t, n, listSessions(t, n)); s.Status != proto.StatusInterrupted {
		t.Fatalf("status %q, want %q", s.Status, proto.StatusInterrupted)
	}
	if cause := n.stopCause(sidA); cause != proto.StopRestart {
		t.Fatalf("stop cause %q, want %q", cause, proto.StopRestart)
	}
}

func TestRestartCauseGoesOnceTheAgentIsSeenRunning(t *testing.T) {
	n, f, home := restartedNode(t)
	n.state.stopped(sidA, proto.StopRestart)
	herdrShows(f, home, true)
	if s := restartRow(t, n, listSessions(t, n)); s.Status != proto.StatusWorking {
		t.Fatalf("status %q, want %q", s.Status, proto.StatusWorking)
	}
	if cause := n.stopCause(sidA); cause != proto.StopUnknown {
		t.Fatalf("stop cause %q still recorded for a running Agent", cause)
	}
}

// A personad-only hot restart (herdr socket and host boot both predate the session) never marks an already-stopped
// session as interrupted or overwrites it with StopRestart; a real herdr restart after the session ran still does.
func TestHotRestartVsHerdrRestartBoundary(t *testing.T) {
	n, f, home := herdrNode(t)
	now := time.Now().UTC()
	oldHost := now.Add(-6 * time.Hour)
	n.boot.host, n.boot.node = oldHost, now
	if err := os.Chtimes(f.sock, oldHost, oldHost); err != nil {
		t.Fatal(err)
	}
	f.reply("session.snapshot", snapshot(nil, nil, nil, nil))
	n.state.Sessions[sidA] = sessionState{Launcher: "claude", Cwd: home, Pane: restartPane,
		StartedAt: oldHost.Add(2 * time.Hour), RanAt: now.Add(-2 * time.Minute).Unix()}
	n.state.Sessions[sidB] = sessionState{Launcher: "claude", Cwd: home, Pane: "w1:p2",
		StartedAt: oldHost.Add(2 * time.Hour), RanAt: now.Add(-2 * time.Minute).Unix(), StopCause: proto.StopRestart}
	bgTranscript(t, home, home, sidA, "hot-restart")
	bgTranscript(t, home, home, sidB, "stale-restart")

	list := byID(listSessions(t, n))
	if list[sidA].Status != proto.StatusOffline || n.stopCause(sidA) != proto.StopUnknown {
		t.Fatalf("hot restart misclassified sidA: status=%q cause=%q", list[sidA].Status, n.stopCause(sidA))
	}
	if list[sidB].Status != proto.StatusOffline {
		t.Fatalf("hot restart kept stale StopRestart as interrupted: status=%q", list[sidB].Status)
	}
	if err := os.Chtimes(f.sock, now, now); err != nil {
		t.Fatal(err)
	}
	list = byID(listSessions(t, n))
	if list[sidA].Status != proto.StatusInterrupted || n.stopCause(sidA) != proto.StopRestart {
		t.Fatalf("herdr restart should mark sidA interrupted: status=%q cause=%q", list[sidA].Status, n.stopCause(sidA))
	}
}
