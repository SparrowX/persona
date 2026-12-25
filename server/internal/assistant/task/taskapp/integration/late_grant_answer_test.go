package integration_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/askround"
	"github.com/nwverse/persona/server/internal/assistant/ownerwait"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// A read-only Agent's question whose card expired is a to-do. Pressing its option that grants execution there gives the
// Agent's task the grant its live card would have given, which task_scope then takes; anything the live card would not
// have granted on, and a question about work the task no longer has, still grants nothing.
func TestLateAnswerGrantsLikeItsLiveCard(t *testing.T) {
	const question, allow = "May I run the commands?", "Allow"
	for _, tc := range []struct {
		name, option string
		unbound      bool // the card was bound to no task
		earlier      bool // it was asked before the Agent had the task
		press        bool // the owner's own press on the to-do
		reopened     bool // the task was closed and reopened since
		rescoped     bool // what the task is to do was changed since
		grants       bool
	}{
		{name: "the owner allows it", option: allow, press: true, grants: true},
		{name: "the owner keeps it read-only", option: "Keep reading", press: true},
		{name: "not the owner's own press", option: allow},
		{name: "asked before this Agent had the task", option: allow, earlier: true, press: true},
		{name: "bound to no task", option: allow, press: true, unbound: true},
		{name: "a press that names no option", press: true},
		{name: "the task was reopened since", option: allow, press: true, reopened: true},
		{name: "the task's scope was changed since", option: allow, press: true, rescoped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hub := newPermTestHub()
			svc, database := setupPermService(t, hub)
			hub.setSessions("box", proto.Session{SessionID: "ro000001", MachineID: "box", Agent: "claude", Launcher: "claude", Cwd: "/code/app",
				PermissionMode: proto.ModePlan, Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now().UTC()})
			if _, err := runToolOn(t, svc, "server", "conv1", "agent_send", map[string]any{"machine": "box", "session_id": "ro000001", "text": "Count the nodes",
				"task": map[string]any{"title": "Count the nodes", "readonly": true, "done_when": []string{"numbers posted"}}}); err != nil {
				t.Fatal(err)
			}
			var list struct {
				Todos []struct {
					ID     string `json:"id"`
					Agents []struct {
						LinkedAt time.Time `json:"linked_at"`
					} `json:"agents"`
				} `json:"todos"`
			}
			if err := json.Unmarshal(permHTTP(t, svc, http.MethodGet, "/api/v1/todos", nil, "", http.StatusOK), &list); err != nil || len(list.Todos) != 1 || len(list.Todos[0].Agents) != 1 {
				t.Fatalf("todos: %v %+v", err, list)
			}
			asked := time.Now().UTC().Truncate(time.Microsecond)
			if tc.earlier {
				asked = list.Todos[0].Agents[0].LinkedAt.Add(-time.Hour).UTC()
			}
			if tc.rescoped {
				if out, err := runToolOn(t, svc, "server", "conv1", "task_scope", map[string]any{"todo_id": list.Todos[0].ID, "change": "Count the racks as well.", "why": "The first count left them out."}); err != nil {
					t.Fatalf("task_scope: %v (%s)", err, out)
				}
			}
			for _, done := range []bool{true, false} {
				if tc.reopened {
					permHTTP(t, svc, http.MethodPatch, "/api/v1/todos/"+list.Todos[0].ID, map[string]any{"done": done}, "", http.StatusOK)
				}
			}
			svc.Close() // the card and its to-do are what an earlier run of the server left
			task := list.Todos[0].ID
			card := proto.Interaction{ID: "ix_late", MachineID: "box", SessionID: "ro000001", Kind: proto.IxQuestion, ToolName: "ask_user", TodoID: wireids.TodoID(task),
				CreatedAt: asked, Questions: []proto.Question{{Question: question, Recommend: allow, Options: []proto.QuestionOption{{Label: allow, GrantsExecute: true}, {Label: "Keep reading"}}}}}
			if tc.unbound {
				card.TodoID = ""
			}
			record := askround.TodoRecord(card, askround.Questions(card), "", nil)
			for _, err := range []error{
				database.InsertInteraction(t.Context(), card), database.FinishInteraction(t.Context(), card.ID, "expired", nil),
				database.CreateTodo(t.Context(), db.TodoRow{ID: string(record.TodoID), Title: question, CreatedAt: card.CreatedAt, UpdatedAt: card.CreatedAt}),
				database.PutSetting(t.Context(), askround.Key, []askround.AskTodo{record}),
			} {
				if err != nil {
					t.Fatal(err)
				}
			}
			svc = newService(assistant.Options{Hub: hub, Store: func() assistant.Store { return database }, Logf: safeTestLogf(t)})
			t.Cleanup(svc.Close)
			path, body := "/api/v1/todos/"+string(record.TodoID)+"/accept", map[string]any{"asked_at": card.CreatedAt.Format(time.RFC3339Nano)}
			if tc.option != "" {
				body["option"] = tc.option
			}
			if tc.press {
				permHTTP(t, svc, http.MethodPost, path, body, "", http.StatusOK)
			} else if code, raw := permStatus(svc, path, body); code != http.StatusOK {
				t.Fatalf("answer: %d %s", code, raw)
			}
			rows, err := database.ListTodoDecisions(t.Context(), task, false)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.grants {
				for _, row := range rows {
					if row.GrantsExecute {
						t.Errorf("granted: %+v", row)
					}
				}
				return
			}
			if len(rows) != 1 || !rows[0].GrantsExecute || rows[0].Source != db.DecisionCard || rows[0].Choice != allow || rows[0].SourceMachine != "box" || rows[0].SourceSession != "ro000001" ||
				rows[0].SourceMessage != ownerwait.DecisionSourceMessage(card.CreatedAt, time.Time{}) {
				t.Fatalf("the task's decisions = %+v, want the grant its live card would have recorded", rows)
			}
			if out, err := runToolOn(t, svc, "server", "conv1", "task_scope", map[string]any{"todo_id": task, "work_mode": "execute", "decision_id": rows[0].ID,
				"change": "Run the commands.", "why": "The owner allowed it."}); err != nil {
				t.Fatalf("task_scope refused the grant: %v (%s)", err, out)
			}
		})
	}
}
