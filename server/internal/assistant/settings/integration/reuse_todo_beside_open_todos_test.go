package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Two open to-dos that continue nothing, then a task planned on a third, earlier to-do with todo_id and no continues:
// the plan and its Start go through and the task runs on that to-do. From #41303 until #41597 the plan was refused
// ("continues:  is already carried on by …"), because the successor walk took every to-do with no continuation as a
// successor of the empty continuation.
func TestTaskOnAnExistingTodoStartsBesideOpenTodosThatContinueNothing(t *testing.T) {
	ctx := t.Context()
	st := &standingHoldMemStore{fleetTestStore: newFleetTestStore()}
	if err := st.PutSetting(ctx, "assistant", map[string]any{"main": "main-1", "machine_id": "server", "timezone": "UTC"}); err != nil {
		t.Fatal(err)
	}
	seedGuidedOwner(t, st, "main-1")
	hub := newGuidedPgHub()
	s := newStandingHoldMemService(t, st, &standingHoldBroadcastHub{guidedPgHub: hub})
	hub.gitStatus = func(_, cwd string) (proto.RepositoryIdentity, error) {
		return proto.RepositoryIdentity{Version: 1, PathResolved: true, IsRepo: true, Cwd: cwd, Root: cwd, CommonDir: cwd + "/.git"}, nil
	}
	hub.workspaceResFn = func(_, p string) (proto.Workspace, error) {
		return proto.Workspace{ID: p, Cwd: p, Available: true}, nil
	}
	var failedOnce atomic.Bool
	hub.onSessionStart = func(string, json.RawMessage) (json.RawMessage, error, bool) {
		if failedOnce.CompareAndSwap(false, true) { // the first to-do's start fails, so it closes and can be reused
			return nil, &rpc.Error{Code: proto.CodeLauncherMissing, Message: "simulated start failure"}, true
		}
		return nil, nil, false
	}
	type todoRow struct {
		ID     string     `json:"id"`
		DoneAt *time.Time `json:"done_at"`
	}
	todos := func() []todoRow {
		w := httptest.NewRecorder()
		s.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/todos?all=1", nil))
		var resp struct {
			Todos []todoRow `json:"todos"`
		}
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &resp) != nil {
			return nil
		}
		return resp.Todos
	}
	// planAndStart plans one task as main-1, starts its plan when it waits for the owner's Start (a plan that needs no
	// Start begins by itself), and returns the stored plan once it has started.
	planAndStart := func(task map[string]any) db.TaskPlanRow {
		t.Helper()
		before, err := st.TaskPlans(ctx, "main-1")
		if err != nil {
			t.Fatal(err)
		}
		if res, text := callTaskPlan(t, s, "main-1", task); res.IsError {
			t.Fatalf("task_plan %v: %s", task["title"], text)
		}
		plans, err := st.TaskPlans(ctx, "main-1")
		if err != nil {
			t.Fatal(err)
		}
		var plan db.TaskPlanRow
		for _, p := range plans {
			if !slices.ContainsFunc(before, func(b db.TaskPlanRow) bool { return b.ID == p.ID }) {
				plan = p
			}
		}
		if plan.ID == "" {
			t.Fatalf("task_plan %v made no plan: %+v", task["title"], plans)
		}
		if plan.State == "open" {
			if w := startPlanHTTP(t, s, plan.ID); w.Code != http.StatusOK {
				t.Fatalf("Start of %v = %d %s", task["title"], w.Code, w.Body)
			}
		}
		if !pollGuidedUntil(5*time.Second, func() bool {
			row, err := st.TaskPlan(ctx, plan.ID)
			if err == nil && row != nil {
				plan = *row
			}
			return plan.State == "started"
		}) {
			t.Fatalf("the plan for %v did not start: %+v", task["title"], plan)
		}
		return plan
	}

	planAndStart(map[string]any{"title": "Fix login crash", "prompt": "First attempt", "machine": "box2", "cwd": "/code/app",
		"done_when": []string{"checks pass"}})
	var reuse string
	if !pollGuidedUntil(5*time.Second, func() bool {
		list := todos()
		if len(list) != 1 || list[0].DoneAt == nil {
			return false
		}
		reuse = list[0].ID
		return true
	}) {
		t.Fatalf("the first to-do did not close after its failed start: %+v", todos())
	}
	for _, dir := range []string{"/code/one", "/code/two"} {
		planAndStart(map[string]any{"title": "Work in " + dir, "prompt": "Work in " + dir, "machine": "box", "cwd": dir,
			"workspace": map[string]any{"existing": dir, "queue": false}, "launcher": "codex", "done_when": []string{"checks pass"}})
	}
	if !pollGuidedUntil(5*time.Second, func() bool {
		open := 0
		for _, td := range todos() {
			if td.ID != reuse && td.DoneAt == nil {
				open++
			}
		}
		return open == 2
	}) {
		t.Fatalf("want two open to-dos beside %s: %+v", reuse, todos())
	}

	plan := planAndStart(map[string]any{"title": "Fix login crash", "prompt": "Fix the login crash", "machine": "box", "cwd": "/code/app",
		"workspace": map[string]any{"existing": "/code/app", "queue": false}, "launcher": "codex", "todo_id": reuse,
		"done_when": []string{"checks pass"}})
	var tasks []struct {
		TodoID string `json:"todo_id"`
		Error  string `json:"error"`
	}
	if err := json.Unmarshal(plan.Tasks, &tasks); err != nil || len(tasks) != 1 || tasks[0].TodoID != reuse || tasks[0].Error != "" {
		t.Fatalf("the task on %s did not start on it: err %v, tasks %s", reuse, err, plan.Tasks)
	}
}
