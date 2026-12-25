package integration_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestTaskPlanBoundaryConstraintsFlowAndHubGate(t *testing.T) {
	h := &cleanupTestHub{workspaceStartHub: newWorkspaceStartHub("/example/home", "/code/app")}
	h.setSessions("server",
		proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Cwd: "/home/server/.persona/assistant"},
	)
	st := newDecisionOnlyStore()
	s := newService(assistant.Options{Hub: h, Devices: devices.New(devices.Options{}), Store: func() assistant.Store { return st }, Logf: func(string, ...any) {}})
	requireCleanupHTTP(t, s, http.MethodPut, "/api/v1/assistant", map[string]string{"machine_id": "server", "main": "conv1"})

	// 0. Legacy node without BoundaryConstraints capability must fail closed for constrained tasks
	// while still allowing unconstrained tasks (plain-text out_of_bounds only).
	if _, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title": "Constrained on legacy node", "readonly": false, "role": "worker",
		"machine": "box", "cwd": "/code/app", "workspace": "none",
		"why": "box has the repo", "user_requested": true,
		"prompt": "Check files.", "done_when": []string{"Checked"},
		"boundary_constraints": map[string]any{"no_git_push_merge": true},
	}}}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "boundary_constraints") {
		t.Fatalf("expected legacy node refusal for constrained task, got %v", err)
	}
	if h.cleanupStarts() != 0 {
		t.Fatalf("legacy node must not receive session.start for constrained task, got %d starts", h.cleanupStarts())
	}

	// Enable boundary_constraints capability on box for the full enforcement flow.
	for i := range h.devices {
		if h.devices[i].ID == "box" {
			h.devices[i].BoundaryConstraints = true
		}
	}

	// 1. Contradictory boundary_constraints fails closed before creating any plan.
	if _, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title": "Bad boundary task", "readonly": false, "role": "worker",
		"machine": "box", "cwd": "/code/app", "workspace": "none",
		"why": "box has the repo", "user_requested": true,
		"prompt": "Check files.", "done_when": []string{"Checked"},
		"boundary_constraints": map[string]any{
			"no_file_writes": true,
			"writable_roots": []string{"/code/app"},
		},
	}}}); err == nil || !strings.Contains(err.Error(), "no_file_writes") {
		t.Fatalf("expected contradictory boundary_constraints refusal, got %v", err)
	}

	// 2. Valid task_plan with both free-text out_of_bounds (advisory) and structured boundary_constraints.
	out, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title": "Scoped audit task", "readonly": false, "owner_step": "irreversible", "role": "worker",
		"machine": "box", "cwd": "/code/app", "workspace": "none", "permission": "bypassPermissions",
		"why": "box has the repo", "user_requested": false,
		"prompt":        "Audit only docs and report findings.",
		"goal":          "Audit docs safely",
		"done_when":     []string{"Audit summary reported"},
		"out_of_bounds": []string{"Do not modify unrelated packages"},
		"boundary_constraints": map[string]any{
			"no_git_push_merge": true,
			"no_outward_send":   true,
			"writable_roots":    []string{"/code/app/docs"},
			"denied_tools":      []string{"task_spawn"},
		},
	}}})
	if err != nil {
		t.Fatalf("task_plan with boundary_constraints failed: %v (%s)", err, out)
	}
	planID := cleanupPlanID.FindString(out)
	if planID == "" {
		t.Fatalf("missing plan id in output: %s", out)
	}
	planPath := taskPlansPath + planID

	// Verify brief carries both advisory out_of_bounds and enforceable boundary_constraints.
	var card struct{ Plan assistant.TaskPlan }
	if err := json.Unmarshal(requireCleanupHTTP(t, s, http.MethodGet, planPath, nil), &card); err != nil {
		t.Fatal(err)
	}
	task := card.Plan.Tasks[0]
	if task.Brief == nil || len(task.Brief.OutOfBounds) != 1 || !task.Brief.BoundaryConstraints.Active() {
		t.Fatalf("expected brief with out_of_bounds and boundary_constraints, got %+v", task.Brief)
	}
	if !task.Brief.BoundaryConstraints.NoGitPushMerge || !task.Brief.BoundaryConstraints.NoOutwardSend {
		t.Fatalf("unexpected brief boundary_constraints: %+v", task.Brief.BoundaryConstraints)
	}

	// 3. Irreversible plan Start rejects edits that attempt to alter boundary_constraints.
	editCode, editBody := resumeHTTPJSON(t, s, http.MethodPost, planPath+"/start", map[string]any{
		"tasks": []map[string]any{{
			"boundary_constraints": map[string]any{"no_git_push_merge": false, "no_outward_send": false},
		}},
	})
	if editCode == http.StatusOK {
		t.Fatalf("expected Start edit relaxing boundary_constraints on irreversible plan to fail, got 200 %s", editBody)
	}

	// 4. Approve Start and verify session.start receives boundary_constraints wire parameter.
	requireCleanupHTTP(t, s, http.MethodPost, planPath+"/start", nil)
	waitWorkspaceCond(t, "constrained task to start", func() bool { return h.cleanupStarts() == 1 })
	h.wsMu.Lock()
	startParams := h.backendStarts[0]
	h.wsMu.Unlock()
	rawBC, err := json.Marshal(startParams[proto.ParamBoundaryConstraints])
	if err != nil {
		t.Fatal(err)
	}
	var sentBC proto.BoundaryConstraints
	if err := json.Unmarshal(rawBC, &sentBC); err != nil || !sentBC.NoGitPushMerge || !sentBC.NoOutwardSend {
		t.Fatalf("session.start params missing expected boundary_constraints: %s (%v)", rawBC, err)
	}

	// Locate started worker session id to verify hub MCP gate enforcement.
	var startedCard struct{ Plan assistant.TaskPlan }
	if err := json.Unmarshal(requireCleanupHTTP(t, s, http.MethodGet, planPath, nil), &startedCard); err != nil {
		t.Fatal(err)
	}
	todoID := startedCard.Plan.Tasks[0].TodoID
	if todoID == "" {
		t.Fatal("started task missing todo_id")
	}
	waitWorkspaceCond(t, "todo linked agent", func() bool { return len(readTodoAPI(t, s, todoID).Agents) > 0 })
	ag := readTodoAPI(t, s, todoID).Agents[0]
	workerMachine, workerSession := ag.MachineID, ag.SessionID

	callWorkerMCP := func(tool string, args map[string]any) proto.ToolResult {
		t.Helper()
		rawArgs, _ := json.Marshal(args)
		return callAgentTool(t, s, workerMachine, workerSession, tool, rawArgs)
	}

	toolText := func(tr proto.ToolResult) string {
		if len(tr.Content) == 0 {
			return ""
		}
		return tr.Content[0].Text
	}

	// Hub gate blocks outward send (a2a_send, phone_notify) and denied_tools (task_spawn).
	for _, blockedTool := range []string{"a2a_send", "phone_notify", "task_spawn"} {
		tr := callWorkerMCP(blockedTool, map[string]any{})
		if !tr.IsError || !strings.Contains(toolText(tr), "boundary_constraints") {
			t.Fatalf("hub gate should deny %s, got isError=%v text=%q", blockedTool, tr.IsError, toolText(tr))
		}
	}

	// Hub gate enforces writable_roots on file_transfer even when no_file_writes is false.
	for _, badTransfer := range []map[string]any{
		{"direction": "fetch", "machine": "server", "path": "/tmp/a.txt", "dest": "/code/app/other/a.txt"},
		{"direction": "fetch", "machine": "server", "path": "/tmp/a.txt", "dest": "/code/app/docs/../secret.txt"},
		{"direction": "fetch", "machine": "server", "path": "/tmp/a.txt"},
		{"direction": "send", "machine": "server", "path": "/code/app/docs/a.txt", "dest": "/tmp/a.txt"},
	} {
		tr := callWorkerMCP("file_transfer", badTransfer)
		if !tr.IsError || !strings.Contains(toolText(tr), "writable_roots") {
			t.Fatalf("hub gate should deny file_transfer %+v with writable_roots, got isError=%v text=%q", badTransfer, tr.IsError, toolText(tr))
		}
	}
	trInRoot := callWorkerMCP("file_transfer", map[string]any{
		"direction": "fetch", "machine": "server", "path": "/tmp/a.txt", "dest": "/code/app/docs/report.md",
	})
	if strings.Contains(toolText(trInRoot), "boundary_constraints") {
		t.Fatalf("in-root file_transfer should pass boundary_constraints gate, got %q", toolText(trInRoot))
	}

	// Hub gate allows internal supervision reporting (todo_decisions).
	trAllow := callWorkerMCP("todo_decisions", map[string]any{})
	if trAllow.IsError && strings.Contains(toolText(trAllow), "boundary_constraints") {
		t.Fatalf("hub gate unexpectedly blocked todo_decisions: %q", toolText(trAllow))
	}

	// 5. Owner todo handoff preserves boundary_constraints and refuses legacy target machines fail-closed.
	h.devices = append(h.devices,
		assistant.Device{ID: "legacy-box", Name: "LegacyBox", Home: "/example/home", Online: true, Reachable: true, ClaudeVersion: "2.1.0", BoundaryConstraints: false},
		assistant.Device{ID: "box2", Name: "Box2", Home: "/example/home", Online: true, Reachable: true, ClaudeVersion: "2.1.0", BoundaryConstraints: true},
	)
	h.setSessions("box", proto.Session{
		SessionID: workerSession, MachineID: "box", Status: proto.StatusIdle, Cwd: "/code/app", Launcher: "claude", PermissionMode: "bypassPermissions",
	})
	legacyHandoffCode, legacyHandoffBody := resumeHTTPJSON(t, s, http.MethodPost, "/api/v1/todos/"+todoID+"/handoff", map[string]any{
		"machine": "legacy-box", "launcher": "claude",
	})
	if legacyHandoffCode == http.StatusOK {
		t.Fatalf("handoff of constrained todo onto legacy node must fail closed, got 200 %s", legacyHandoffBody)
	}
	if h.cleanupStarts() != 1 {
		t.Fatalf("rejected handoff to legacy node must not start replacement session, got %d starts", h.cleanupStarts())
	}

	handoffCode, handoffBody := resumeHTTPJSON(t, s, http.MethodPost, "/api/v1/todos/"+todoID+"/handoff", map[string]any{
		"machine": "box2", "launcher": "claude",
	})
	if handoffCode != http.StatusOK {
		t.Fatalf("handoff of constrained todo onto capable node failed (%d): %s", handoffCode, handoffBody)
	}
	waitWorkspaceCond(t, "handoff replacement started", func() bool { return h.cleanupStarts() == 2 })
	h.wsMu.Lock()
	handoffStart := h.backendStarts[1]
	h.wsMu.Unlock()
	rawHandoffBC, err := json.Marshal(handoffStart[proto.ParamBoundaryConstraints])
	if err != nil {
		t.Fatal(err)
	}
	var handoffBC proto.BoundaryConstraints
	if err := json.Unmarshal(rawHandoffBC, &handoffBC); err != nil || !handoffBC.NoGitPushMerge || !handoffBC.NoOutwardSend || len(handoffBC.WritableRoots) != 1 || handoffBC.WritableRoots[0] != "/code/app/docs" {
		t.Fatalf("owner todo handoff dropped boundary_constraints: %s (%v)", rawHandoffBC, err)
	}

	// 6. Legacy plain-text out_of_bounds without boundary_constraints remains 100% compatible even on a legacy node.
	legacyOut, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title": "Legacy bounds task", "readonly": false, "role": "worker",
		"machine": "legacy-box", "cwd": "/code/app", "workspace": "none", "permission": "bypassPermissions",
		"why": "legacy-box has the repo", "user_requested": true,
		"prompt":        "Update README.",
		"done_when":     []string{"README updated"},
		"out_of_bounds": []string{"Leave other files untouched"},
	}}})
	if err != nil {
		t.Fatalf("legacy out_of_bounds task_plan on legacy node failed: %v (%s)", err, legacyOut)
	}
	waitWorkspaceCond(t, "legacy task to start", func() bool { return h.cleanupStarts() == 3 })
	h.wsMu.Lock()
	legacyStart := h.backendStarts[2]
	h.wsMu.Unlock()
	if _, hasBC := legacyStart[proto.ParamBoundaryConstraints]; hasBC {
		t.Fatalf("legacy task without boundary_constraints should omit %s from start params: %+v", proto.ParamBoundaryConstraints, legacyStart)
	}

	// 7. Relative writable_roots (e.g. ["docs"]) resolve against the task/session cwd in the hub file_transfer gate.
	relOut, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title": "Relative root task", "readonly": false, "role": "worker",
		"machine": "box", "cwd": "/code/app", "workspace": "none", "permission": "bypassPermissions",
		"why": "box has the repo", "user_requested": true,
		"prompt":               "Fetch docs artifact.",
		"done_when":            []string{"Artifact fetched"},
		"boundary_constraints": map[string]any{"writable_roots": []string{"docs"}},
	}}})
	if err != nil {
		t.Fatalf("relative writable_roots task_plan failed: %v (%s)", err, relOut)
	}
	relPlanID := cleanupPlanID.FindString(relOut)
	if relPlanID == "" {
		t.Fatalf("missing plan id in relative-root output: %s", relOut)
	}
	waitWorkspaceCond(t, "relative-root task to start", func() bool { return h.cleanupStarts() == 4 })
	var relCard struct{ Plan assistant.TaskPlan }
	if err := json.Unmarshal(requireCleanupHTTP(t, s, http.MethodGet, "/api/v1/task-plans/"+relPlanID, nil), &relCard); err != nil {
		t.Fatal(err)
	}
	relTodoID := relCard.Plan.Tasks[0].TodoID
	waitWorkspaceCond(t, "relative-root todo linked agent", func() bool { return len(readTodoAPI(t, s, relTodoID).Agents) > 0 })
	relAg := readTodoAPI(t, s, relTodoID).Agents[0]
	h.setSessions("box",
		proto.Session{SessionID: workerSession, MachineID: "box", Status: proto.StatusIdle, Cwd: "/code/app", Launcher: "claude"},
		proto.Session{SessionID: relAg.SessionID, MachineID: "box", Status: proto.StatusWorking, Cwd: "/code/app", Launcher: "claude"},
	)
	callRelWorker := func(args map[string]any) proto.ToolResult {
		t.Helper()
		rawArgs, _ := json.Marshal(args)
		return callAgentTool(t, s, relAg.MachineID, relAg.SessionID, "file_transfer", rawArgs)
	}
	if tr := callRelWorker(map[string]any{"direction": "fetch", "machine": "server", "path": "/tmp/a.txt", "dest": "/code/app/src/main.go"}); !tr.IsError || !strings.Contains(toolText(tr), "writable_roots") {
		t.Fatalf("relative writable_roots should deny out-of-root file_transfer, got isError=%v text=%q", tr.IsError, toolText(tr))
	}
	if tr := callRelWorker(map[string]any{"direction": "fetch", "machine": "server", "path": "/tmp/a.txt", "dest": "/code/app/docs/report.md"}); strings.Contains(toolText(tr), "boundary_constraints") {
		t.Fatalf("relative writable_roots should allow sessionCwd/docs file_transfer, got %q", toolText(tr))
	}
}
