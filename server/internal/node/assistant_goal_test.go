package node

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAssistantSessionsReportsGoal(t *testing.T) {
	t.Setenv("PERSONA_HOME", "")
	n, proj := claudeHome(t)
	n.metas, n.bgScans = map[string]quickMeta{}, map[string]*bgScan{}
	n.state = newState()

	const id = "11111111-1111-4111-8111-111111111111"
	cwd := identity.AssistantDir(n.home)
	transcriptPath := filepath.Join(proj, id+".jsonl")
	body := strings.Join([]string{
		`{"type":"user","uuid":"u1","cwd":"` + cwd + `","timestamp":"2026-12-24T08:00:00Z","message":{"role":"user","content":"keep checking until tests pass"}}`,
		`{"type":"attachment","uuid":"g1","timestamp":"2026-12-24T08:00:01Z","attachment":{"type":"goal_status","met":false,"sentinel":true,"condition":"all tests pass"}}`,
		`{"type":"assistant","uuid":"a1","timestamp":"2026-12-24T08:00:02Z","message":{"role":"assistant","content":[{"type":"text","text":"Working on it."}]}}`,
	}, "\n") + "\n"
	writeFile(t, transcriptPath, body)
	n.setPath(id, transcriptPath)

	proc := &assistantProc{
		id:         id,
		cwd:        cwd,
		launcher:   "claude",
		agent:      "claude",
		lastActive: time.Now(),
		exited:     make(chan struct{}),
	}
	n.processes.Register(id, "", proc)

	var found *proto.Session
	for _, s := range n.assistantSessionsIn(nil) {
		if s.SessionID == id {
			cp := s
			found = &cp
			break
		}
	}
	if found == nil {
		t.Fatalf("assistantSessionsIn did not list %s", id)
	}
	if found.Goal == nil || found.Goal.Objective != "all tests pass" || found.Goal.Status != proto.GoalActive {
		t.Fatalf("assistantSessionsIn Goal = %+v, want active goal %q", found.Goal, "all tests pass")
	}
}

func TestScanOfflineReportsGoal(t *testing.T) {
	t.Setenv("PERSONA_HOME", "")
	n, _ := claudeHome(t)
	n.metas, n.bgScans = map[string]quickMeta{}, map[string]*bgScan{}
	n.state = newState()

	const id = "22222222-2222-4222-8222-222222222222"
	cwd := identity.AssistantDir(n.home)
	proj := filepath.Join(n.home, ".claude", "projects", n.assistantProject())
	if err := os.MkdirAll(proj, 0o700); err != nil {
		t.Fatal(err)
	}
	transcriptPath := filepath.Join(proj, id+".jsonl")
	// Pad past scanOffline's 2 KB small-file probe threshold.
	pad := strings.Repeat("x", 2200)
	body := strings.Join([]string{
		`{"type":"user","uuid":"u1","cwd":"` + cwd + `","timestamp":"2026-12-24T08:00:00Z","message":{"role":"user","content":"` + pad + `"}}`,
		`{"type":"attachment","uuid":"g1","timestamp":"2026-12-24T08:00:01Z","attachment":{"type":"goal_status","met":false,"sentinel":true,"condition":"deploy succeeds"}}`,
		`{"type":"assistant","uuid":"a1","timestamp":"2026-12-24T08:00:02Z","message":{"role":"assistant","content":[{"type":"text","text":"Waiting for deploy."}]}}`,
	}, "\n") + "\n"
	writeFile(t, transcriptPath, body)
	n.state.Sessions[id] = sessionState{Cwd: cwd, Launcher: "claude", StartedAt: time.Now()}

	var found *proto.Session
	for _, s := range n.scanOffline() {
		if s.SessionID == id {
			cp := s
			found = &cp
			break
		}
	}
	if found == nil {
		t.Fatalf("scanOffline did not list %s", id)
	}
	if found.Goal == nil || found.Goal.Objective != "deploy succeeds" || found.Goal.Status != proto.GoalActive {
		t.Fatalf("scanOffline Goal = %+v, want active goal %q", found.Goal, "deploy succeeds")
	}
}

func TestCodexAssistantsAtRestReportsGoal(t *testing.T) {
	n := remoteTestNode(t)
	dir := filepath.Join(n.codexHome(), "sessions", "2026", "12", "24")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	cwd := identity.AssistantDir(n.home)
	const id = "33333333-3333-4333-8333-333333333333"
	rollout := filepath.Join(dir, "rollout-2026-12-24T08-00-00-"+id+".jsonl")
	body := strings.Join([]string{
		`{"timestamp":"2026-12-24T08:00:00Z","type":"session_meta","payload":{"originator":"codex_sdk_ts","cwd":"` + cwd + `"}}`,
		`{"timestamp":"2026-12-24T08:00:01Z","type":"event_msg","payload":{"type":"thread_goal_updated","goal":{"objective":"Keep CI green","status":"active","tokensUsed":150,"tokenBudget":1000,"timeUsedSeconds":20}}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(rollout, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	n.state.mu.Lock()
	n.state.Sessions[id] = sessionState{Cwd: cwd, Launcher: "codex", StartedAt: time.Now()}
	n.state.mu.Unlock()

	var found *proto.Session
	for _, s := range n.codexAssistantsAtRest(nil) {
		if s.SessionID == id {
			cp := s
			found = &cp
			break
		}
	}
	if found == nil {
		t.Fatalf("codexAssistantsAtRest did not list %s", id)
	}
	if found.Goal == nil || found.Goal.Objective != "Keep CI green" || found.Goal.Status != proto.GoalActive {
		t.Fatalf("codexAssistantsAtRest Goal = %+v, want active goal %q", found.Goal, "Keep CI green")
	}
}
