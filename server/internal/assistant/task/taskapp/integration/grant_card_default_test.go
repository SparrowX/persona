package integration_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/proto"
)

// A read-only task's card that recommends letting the work run commands waits for the owner's press, because a default
// grants nothing: it is raised without the ordinary 24-hour default, a default asked for is refused, and a deadline that
// asks for none only reminds. The same card recommending to stop keeps the ordinary default.
func TestGrantCardWaitsForTheOwnersPress(t *testing.T) {
	for _, tc := range []struct {
		name, recommend string
		args            map[string]any
		deadline        time.Duration
		ends, refused   string
	}{
		{name: "nothing said", recommend: "Allow", ends: askround.DefaultNever},
		{name: "a default asked for", recommend: "Allow", args: map[string]any{"deadline": "2h", "reversible": true}, refused: "reversible must be false"},
		{name: "a deadline without a default", recommend: "Allow", args: map[string]any{"deadline": "2h", "reversible": false}, deadline: 2 * time.Hour, ends: askround.DefaultNever},
		{name: "a recommendation that grants nothing", recommend: "Stop", deadline: 24 * time.Hour, ends: askround.DefaultTaken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub := newPermTestHub()
			svc, _ := setupPermService(t, hub)
			hub.setSessions("box", proto.Session{SessionID: "ro000001", MachineID: "box", Agent: "claude", Launcher: "claude", Cwd: "/code/app",
				PermissionMode: proto.ModePlan, Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now().UTC()})
			if _, err := runToolOn(t, svc, "server", "conv1", "agent_send", map[string]any{"machine": "box", "session_id": "ro000001", "text": "Count the nodes",
				"task": map[string]any{"title": "Count the nodes", "readonly": true, "done_when": []string{"numbers posted"}}}); err != nil {
				t.Fatal(err)
			}
			var list struct {
				Todos []struct {
					ID  string `json:"id"`
					Ask *struct {
						Deadline time.Time `json:"deadline"`
						Default  string    `json:"default"`
					} `json:"ask"`
				} `json:"todos"`
			}
			todos := func() {
				t.Helper()
				if err := json.Unmarshal(permHTTP(t, svc, http.MethodGet, "/api/v1/todos", nil, "", http.StatusOK), &list); err != nil || len(list.Todos) != 1 {
					t.Fatalf("todos: %v %+v", err, list)
				}
			}
			todos()
			args := map[string]any{"todo_id": list.Todos[0].ID, "verdict": "needs_user", "why_owner": "only_owner_knows", "prior_decision": "none", "new_context": "the session is read-only",
				"headline": "Let it run commands", "recommend": tc.recommend, "cost_of_waiting": "Blocked",
				"options": []map[string]any{{"label": "Allow", "leads_to": "Run commands", "grants_execute": true}, {"label": "Stop", "leads_to": "Close it"}}}
			for k, v := range tc.args {
				args[k] = v
			}
			if out, err := runToolOn(t, svc, "server", "conv1", "task_review", args); (err != nil) != (tc.refused != "") || err != nil && !strings.Contains(err.Error(), tc.refused) {
				t.Fatalf("task_review: %q %v, want refused with %q", out, err, tc.refused)
			}
			if tc.refused != "" {
				return
			}
			todos()
			ask := list.Todos[0].Ask
			if ask == nil || ask.Default != tc.ends || ask.Deadline.IsZero() != (tc.deadline == 0) ||
				tc.deadline > 0 && (time.Until(ask.Deadline) > tc.deadline || time.Until(ask.Deadline) < tc.deadline-time.Minute) {
				t.Fatalf("ask = %+v, want default %q and a deadline in %v", ask, tc.ends, tc.deadline)
			}
		})
	}
}
