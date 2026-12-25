package integration_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// TestAutomaticAdmissionReadonlyOverlapPreAdmission verifies that a fresh automatic task_plan blocked by the
// strict read-only scope gate (even with distinct_from) is refused before any plan, card, to-do or agent start is
// created (#40773).
func TestAutomaticAdmissionReadonlyOverlapPreAdmission(t *testing.T) {
	s, h := newReadonlyFollowupService(t)
	const title = "Audit login crash"
	auditID, _ := startReadonlyAudit(t, s, h, title, false)

	_, body := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/task-plans?conversation=conv1", nil)
	var before struct {
		Plans []json.RawMessage `json:"plans"`
	}
	if err := json.Unmarshal(body, &before); err != nil {
		t.Fatal(err)
	}
	_, feedBody := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/assistant/conversations/conv1/feed", nil)
	var feedBefore struct {
		Items []struct {
			Kind string `json:"kind"`
		} `json:"items"`
	}
	if err := json.Unmarshal(feedBody, &feedBefore); err != nil {
		t.Fatal(err)
	}
	planCardsBefore := 0
	for _, item := range feedBefore.Items {
		if item.Kind == "plan" {
			planCardsBefore++
		}
	}
	startsBefore := h.cleanupStarts()

	_, err := runToolJSON(t, s, "conv1", "task_plan", map[string]any{"tasks": []map[string]any{{
		"title":      title,
		"goal":       "Implement the crash fix",
		"role":       "worker",
		"machine":    "box",
		"cwd":        "/code/app",
		"workspace":  "none",
		"permission": "bypassPermissions",
		"readonly":   false,
		"why":        "box has the repository",
		"prompt":     "Fix the login crash.",
		"done_when":  []string{"Crash fixed and tested"},
		"distinct_from": []map[string]string{{
			"todo_id": auditID,
			"reason":  "Separate writable implementation after the read-only audit",
		}},
	}}})
	if err == nil {
		t.Fatal("expected the read-only scope gate to refuse the automatic plan")
	}
	if !strings.Contains(err.Error(), auditID) || !strings.Contains(err.Error(), "needs_user") {
		t.Fatalf("expected the readonly_overlap refusal naming %s and needs_user: %v", auditID, err)
	}
	if !strings.Contains(err.Error(), "Nothing was dispatched") && !strings.Contains(err.Error(), "未派发任何任务") {
		t.Fatalf("refusal must say nothing was dispatched: %v", err)
	}

	if got := h.cleanupStarts(); got != startsBefore {
		t.Fatalf("refusal launched %d extra agent start(s): %d before", got-startsBefore, startsBefore)
	}
	code, todoBody := resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/todos", nil)
	if code != http.StatusOK {
		t.Fatalf("todos status %d: %s", code, todoBody)
	}
	var todos struct {
		Todos []struct {
			ID string `json:"id"`
		} `json:"todos"`
	}
	if err := json.Unmarshal(todoBody, &todos); err != nil {
		t.Fatal(err)
	}
	if len(todos.Todos) != 1 || todos.Todos[0].ID != auditID {
		t.Fatalf("refusal created to-dos: %+v", todos.Todos)
	}

	code, body = resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/task-plans?conversation=conv1", nil)
	if code != http.StatusOK {
		t.Fatalf("plans status %d: %s", code, body)
	}
	var after struct {
		Plans []json.RawMessage `json:"plans"`
	}
	if err := json.Unmarshal(body, &after); err != nil {
		t.Fatal(err)
	}
	if len(after.Plans) != len(before.Plans) {
		t.Fatalf("refusal persisted a plan: %d before, %d after", len(before.Plans), len(after.Plans))
	}

	_, feedBody = resumeHTTPJSON(t, s, http.MethodGet, "/api/v1/assistant/conversations/conv1/feed", nil)
	var feedAfter struct {
		Items []struct {
			Kind string `json:"kind"`
		} `json:"items"`
	}
	if err := json.Unmarshal(feedBody, &feedAfter); err != nil {
		t.Fatal(err)
	}
	planCardsAfter := 0
	for _, item := range feedAfter.Items {
		if item.Kind == "plan" {
			planCardsAfter++
		}
	}
	if planCardsAfter != planCardsBefore {
		t.Fatalf("refusal posted a plan card: %d before, %d after", planCardsBefore, planCardsAfter)
	}
}
