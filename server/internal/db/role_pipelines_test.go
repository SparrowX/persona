package db

import (
	"encoding/json"
	"errors"
	"testing"
	"time"
)

// Round-17 P1-C: PutTodoRolePipelineIfAgentLinked atomically verifies open-task agent ownership
// and link generation under lockTodoAgentMembership in the same Postgres transaction as the pipeline CAS.
func TestPutTodoRolePipelineIfAgentLinkedAtomic(t *testing.T) {
	ctx := t.Context()
	d := open(t)
	now := time.Now().UTC().Truncate(time.Microsecond)

	if err := d.CreateTodo(ctx, TodoRow{ID: "todo-a", Title: "Task A", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := d.CreateTodo(ctx, TodoRow{ID: "todo-b", Title: "Task B", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	linkedAt1 := now.Add(time.Second)
	if _, err := d.LinkTodoAgent(ctx, "todo-a", "box", "sess-1", "Task A", "/repo", "claude", "", linkedAt1); err != nil {
		t.Fatal(err)
	}
	row1, err := d.PutTodoRolePipeline(ctx, "todo-a", json.RawMessage(`{"step":1}`), 0, now)
	if err != nil || row1.Revision != 1 {
		t.Fatalf("initial PutTodoRolePipeline: row=%+v err=%v", row1, err)
	}

	// Matching active link + exact generation succeeds atomically and bumps revision to 2.
	row2, err := d.PutTodoRolePipelineIfAgentLinked(ctx, "todo-a", "box", "sess-1", linkedAt1, json.RawMessage(`{"step":2}`), 1, now.Add(2*time.Second))
	if err != nil || row2.Revision != 2 {
		t.Fatalf("matching active link failed: row=%+v err=%v", row2, err)
	}

	// Rebinding sess-1 to todo-b does NOT change todo-a's pipeline revision, yet atomic CAS rejects with ErrTodoAgentNotLinked.
	if _, err := d.LinkTodoAgent(ctx, "todo-b", "box", "sess-1", "Task B", "/repo", "claude", "", now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.PutTodoRolePipelineIfAgentLinked(ctx, "todo-a", "box", "sess-1", linkedAt1, json.RawMessage(`{"step":3}`), 2, now.Add(4*time.Second)); !errors.Is(err, ErrTodoAgentNotLinked) {
		t.Fatalf("rebound to todo-b err = %v, want ErrTodoAgentNotLinked", err)
	}
	cur, err := d.TodoRolePipeline(ctx, "todo-a")
	if err != nil || cur.Revision != 2 {
		t.Fatalf("rejected rebind mutated revision: row=%+v err=%v", cur, err)
	}

	// Re-linking sess-1 back to todo-a at a newer generation still rejects stale linkedAt1 (ABA guard).
	linkedAt2 := now.Add(5 * time.Second)
	if _, err := d.LinkTodoAgent(ctx, "todo-a", "box", "sess-1", "Task A", "/repo", "claude", "", linkedAt2); err != nil {
		t.Fatal(err)
	}
	if _, err := d.PutTodoRolePipelineIfAgentLinked(ctx, "todo-a", "box", "sess-1", linkedAt1, json.RawMessage(`{"step":3}`), 2, now.Add(6*time.Second)); !errors.Is(err, ErrTodoAgentNotLinked) {
		t.Fatalf("stale generation err = %v, want ErrTodoAgentNotLinked", err)
	}

	// Unlinking sess-1 from todo-a rejects with ErrTodoAgentNotLinked and leaves revision untouched.
	if err := d.UnlinkTodoAgent(ctx, "todo-a", "box", "sess-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.PutTodoRolePipelineIfAgentLinked(ctx, "todo-a", "box", "sess-1", linkedAt2, json.RawMessage(`{"step":3}`), 2, now.Add(7*time.Second)); !errors.Is(err, ErrTodoAgentNotLinked) {
		t.Fatalf("unlinked err = %v, want ErrTodoAgentNotLinked", err)
	}
	cur, err = d.TodoRolePipeline(ctx, "todo-a")
	if err != nil || cur.Revision != 2 {
		t.Fatalf("rejected unlink mutated revision: row=%+v err=%v", cur, err)
	}
}
