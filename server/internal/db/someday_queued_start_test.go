package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"
)

// Putting a queued start off to Someday cancels the queue with the mark in the same write, and a put-off
// to-do is never claimed for dispatch (#39660). Taking it out of Someday leaves a fresh start possible.
func TestPutOffQueuedStartCancelsQueue(t *testing.T) {
	d, ctx := open(t), t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	const planID, todoID = "plan_paint", "todo_fence"
	until := at.Add(72 * time.Hour)

	if err := d.CreateTodo(ctx, TodoRow{ID: todoID, Title: "Repaint the fence", Origin: "conv1", PlanID: planID, CreatedAt: at, UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}
	run, err := d.QueueTodoRun(ctx, todoID, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The plan waits on another to-do: it has a queued start and the to-do's run is queued.
	tasks := json.RawMessage(`[{"title":"Repaint the fence","todo_id":"` + todoID + `","queue":{"key":"todo_blockers","reason":"waiting","claimed":false,"queued_at":"2026-12-24T00:00:00Z","next_at":"2026-12-24T00:00:00Z"}},` +
		`{"title":"Sibling","todo_id":"todo_paint","queue":{"key":"todo_blockers","queued_at":"2026-12-24T00:00:00Z","next_at":"2026-12-24T00:00:00Z"}}]`)
	if err := d.CreateTaskPlan(ctx, TaskPlanRow{ID: planID, Conversation: "conv1", Tasks: tasks, State: "started", CreatedAt: at, UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}
	if plans, err := d.TaskPlansQueuedForTodo(ctx, todoID); err != nil || len(plans) != 1 {
		t.Fatalf("queued before put off: %+v, %v", plans, err)
	}
	if ready, err := d.UnstartedQueuedTodo(ctx, todoID, planID, at.Add(-time.Minute)); err != nil || !ready {
		t.Fatalf("unstarted queued before put off = %v, %v", ready, err)
	}

	row, err := d.SetTodoSomeday(ctx, todoID, &until)
	if err != nil {
		t.Fatalf("SetTodoSomeday: %v", err)
	}
	if got := readTodoState(t, d, todoID).State; got.Lifecycle != "someday" || got.ExecutionState != "idle" || got.RunEpoch != run.RunEpoch {
		t.Fatalf("state after put off = %+v, want someday/idle in the same run %d", got, run.RunEpoch)
	}
	if !sameMoment(row.SomedayUntil, &until) {
		t.Fatalf("returned mark = %v, want %v", row.SomedayUntil, until)
	}
	if plans, err := d.TaskPlansQueuedForTodo(ctx, todoID); err != nil || len(plans) != 0 {
		t.Fatalf("queue survived put off: %+v, %v", plans, err)
	}
	if ready, err := d.UnstartedQueuedTodo(ctx, todoID, planID, at.Add(-time.Minute)); err != nil || ready {
		t.Fatalf("put-off to-do still reads unstarted queued = %v, %v", ready, err)
	}
	// The sibling task's queue in the same plan is untouched, and has_queue stays true.
	plan, err := d.TaskPlan(ctx, planID)
	if err != nil {
		t.Fatal(err)
	}
	var stored []struct {
		TodoID string          `json:"todo_id"`
		Queue  json.RawMessage `json:"queue"`
	}
	if err := json.Unmarshal(plan.Tasks, &stored); err != nil {
		t.Fatal(err)
	}
	if len(stored) != 2 || stored[0].TodoID != todoID || len(stored[0].Queue) != 0 || stored[1].TodoID != "todo_paint" || len(stored[1].Queue) == 0 {
		t.Fatalf("tasks after put off = %s", plan.Tasks)
	}
	var hasQueue bool
	if err := d.pool.QueryRow(ctx, `SELECT has_queue FROM task_plans WHERE id = $1`, planID).Scan(&hasQueue); err != nil || !hasQueue {
		t.Fatalf("has_queue = %v, %v; want true for the sibling queue", hasQueue, err)
	}
	// A later edit of another task in the plan is not disturbed by the cleared queue.
}

// Putting a queued start off to Someday removes only that task's queue from its plan, even when a sibling task
// in the same plan is edited concurrently and commits first (#39660): the mark's transaction must not overwrite
// the sibling's newer JSONB with a snapshot it read before waiting on the plan row lock.
func TestPutOffQueuedStartKeepsConcurrentSiblingPlanEdit(t *testing.T) {
	d, ctx := open(t), t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	const planID, todoID, siblingID = "plan_sib", "todo_fence", "todo_paint"
	until := at.Add(72 * time.Hour)

	for _, id := range []string{todoID, siblingID} {
		if err := d.CreateTodo(ctx, TodoRow{ID: id, Title: id, Origin: "conv1", PlanID: planID, CreatedAt: at, UpdatedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	run, err := d.QueueTodoRun(ctx, todoID, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	siblingRun := TodoRun{ReopenEpoch: 0, RunEpoch: 3}
	initial := `[` +
		`{"title":"Repaint the fence","todo_id":"` + todoID + `","queue":{"key":"todo_blockers","queued_at":"2026-12-24T00:00:00Z","next_at":"2026-12-24T00:00:00Z"},"todo_run":{"reopen_epoch":` + fmt.Sprintf("%d", run.ReopenEpoch) + `,"run_epoch":` + fmt.Sprintf("%d", run.RunEpoch) + `},"start_attempt":{"idempotency_key":"fence-k1"}},` +
		`{"title":"Buy the paint","todo_id":"` + siblingID + `","todo_run":{"reopen_epoch":0,"run_epoch":3}}` +
		`]`
	if err := d.CreateTaskPlan(ctx, TaskPlanRow{ID: planID, Conversation: "conv1", State: "started",
		Tasks: json.RawMessage(initial), CreatedAt: at, UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}

	// Transaction A: a sibling edit that queues the sibling task and commits while the mark's transaction waits.
	concurrent := `[` +
		`{"title":"Repaint the fence","todo_id":"` + todoID + `","queue":{"key":"todo_blockers","queued_at":"2026-12-24T00:00:00Z","next_at":"2026-12-24T00:00:00Z"},"todo_run":{"reopen_epoch":` + fmt.Sprintf("%d", run.ReopenEpoch) + `,"run_epoch":` + fmt.Sprintf("%d", run.RunEpoch) + `},"start_attempt":{"idempotency_key":"fence-k1"}},` +
		`{"title":"Buy the paint (edited)","todo_id":"` + siblingID + `","queue":{"key":"workspace_occupied","queued_at":"2026-12-24T01:00:00Z","next_at":"2026-12-24T01:00:00Z","claimed":false},"todo_run":{"reopen_epoch":0,"run_epoch":3},"start_attempt":{"idempotency_key":"paint-k2"}}` +
		`]`
	tx1, err := d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx1.Rollback(ctx) }()
	if _, err := tx1.Exec(ctx, `UPDATE task_plans SET tasks = $2::jsonb, has_queue = true, updated_at = $3 WHERE id = $1`,
		planID, concurrent, at.Add(time.Minute)); err != nil {
		t.Fatalf("tx1 update sibling task: %v", err)
	}

	// Transaction B: the owner puts the fence off to Someday while A holds the plan row lock.
	marked := make(chan error, 1)
	go func() {
		_, merr := d.SetTodoSomeday(ctx, todoID, &until)
		marked <- merr
	}()
	waitForPGBackendLock(t, d, ctx, `%task_plans%`, marked)
	if err := tx1.Commit(ctx); err != nil {
		t.Fatalf("tx1 commit: %v", err)
	}
	if err := <-marked; err != nil {
		t.Fatalf("SetTodoSomeday: %v", err)
	}

	plan, err := d.TaskPlan(ctx, planID)
	if err != nil {
		t.Fatal(err)
	}
	var stored []struct {
		Title        string          `json:"title"`
		TodoID       string          `json:"todo_id"`
		Queue        json.RawMessage `json:"queue"`
		Run          *TodoRun        `json:"todo_run"`
		StartAttempt struct {
			Key string `json:"idempotency_key"`
		} `json:"start_attempt"`
	}
	if err := json.Unmarshal(plan.Tasks, &stored); err != nil {
		t.Fatal(err)
	}
	if len(stored) != 2 {
		t.Fatalf("tasks = %s", plan.Tasks)
	}
	if stored[0].TodoID != todoID || len(stored[0].Queue) != 0 || stored[0].Run == nil || *stored[0].Run != run || stored[0].StartAttempt.Key != "fence-k1" {
		t.Fatalf("fence task after put off = %+v (raw %s)", stored[0], plan.Tasks)
	}
	if stored[1].TodoID != siblingID || stored[1].Title != "Buy the paint (edited)" || len(stored[1].Queue) == 0 || stored[1].Run == nil || *stored[1].Run != siblingRun || stored[1].StartAttempt.Key != "paint-k2" {
		t.Fatalf("concurrent sibling edit lost: %+v (raw %s)", stored[1], plan.Tasks)
	}
	var hasQueue bool
	if err := d.pool.QueryRow(ctx, `SELECT has_queue FROM task_plans WHERE id = $1`, planID).Scan(&hasQueue); err != nil || !hasQueue {
		t.Fatalf("has_queue = %v, %v; want true for the sibling queue", hasQueue, err)
	}
}

func TestPutOffQueuedStartClaimGateAndRestore(t *testing.T) {
	d, ctx := open(t), t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	const planID, todoID = "plan_gate", "todo_gate"
	until := at.Add(72 * time.Hour)

	if err := d.CreateTodo(ctx, TodoRow{ID: todoID, Title: "Fence", Origin: "conv1", PlanID: planID, CreatedAt: at, UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.QueueTodoRun(ctx, todoID, false, nil); err != nil {
		t.Fatal(err)
	}
	before := `{"key":"todo_blockers","queued_at":"2026-12-24T00:00:00Z","next_at":"2026-12-24T00:00:00Z"}`
	after := json.RawMessage(`{"key":"todo_blockers","queued_at":"2026-12-24T00:00:00Z","next_at":"2026-12-24T00:00:00Z","claimed":true}`)
	planTask := func(queue string) json.RawMessage {
		return json.RawMessage(`[{"title":"Fence","todo_id":"` + todoID + `","queue":` + queue + `}]`)
	}
	if err := d.CreateTaskPlan(ctx, TaskPlanRow{ID: planID, Conversation: "conv1", State: "started",
		Tasks: planTask(before), CreatedAt: at, UpdatedAt: at}); err != nil {
		t.Fatal(err)
	}
	gate := &TodoDispatchGate{EnforceAfter: true}

	// Before the mark the claim succeeds.
	claimed, err := d.ClaimUnstartedTaskQueue(ctx, planID, 0, todoID, at.Add(-time.Minute), json.RawMessage(before), after, nil, at, gate)
	if err != nil || !claimed {
		t.Fatalf("claim before put off = %v, %v", claimed, err)
	}
	// Put the task back to an unclaimed queue, then put the to-do off to Someday.
	if _, err := d.CompareTaskQueue(ctx, planID, 0, todoID, after, json.RawMessage(before), nil, nil, at.Add(time.Second), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := d.SetTodoSomeday(ctx, todoID, &until); err != nil {
		t.Fatal(err)
	}
	// A peer or an older manager may still hold a queued plan entry for the put-off to-do: the dispatch gate refuses
	// the claim while the Someday mark is ahead.
	if _, err := d.pool.Exec(ctx, `UPDATE task_plans SET tasks = $2, has_queue = true, updated_at = clock_timestamp() WHERE id = $1`, planID, planTask(before)); err != nil {
		t.Fatal(err)
	}
	if claimed, err := d.ClaimUnstartedTaskQueue(ctx, planID, 0, todoID, at.Add(-time.Minute), json.RawMessage(before), after, nil, at.Add(2*time.Second), gate); err != nil || claimed {
		t.Fatalf("claim of put-off todo = %v, %v; want false, nil", claimed, err)
	}
	if claimed, err := d.CompareTaskQueue(ctx, planID, 0, todoID, json.RawMessage(before), after, nil, nil, at.Add(2*time.Second), gate); err != nil || claimed {
		t.Fatalf("compare claim of put-off todo = %v, %v; want false, nil", claimed, err)
	}
	if blockers, err := d.TodoDispatchBlockers(ctx, todoID, *gate); err != nil || len(blockers) != 0 {
		t.Fatalf("blockers = %+v, %v", blockers, err)
	}
	if ready, err := d.UnstartedQueuedTodo(ctx, todoID, planID, at.Add(-time.Minute)); err != nil || ready {
		t.Fatalf("UnstartedQueuedTodo for put-off todo = %v, %v; want false", ready, err)
	}

	// Taking the to-do out of Someday lets a start be queued and claimed again.
	if _, err := d.SetTodoSomeday(ctx, todoID, nil); err != nil {
		t.Fatal(err)
	}
	// QueueTodoRun from idle after leaving Someday starts a fresh queued run.
	if _, err := d.QueueTodoRun(ctx, todoID, true, nil); err != nil {
		t.Fatalf("queue after leaving Someday: %v", err)
	}
	if ready, err := d.UnstartedQueuedTodo(ctx, todoID, planID, at.Add(-time.Minute)); err != nil || !ready {
		t.Fatalf("unstarted queued after leaving Someday = %v, %v", ready, err)
	}
	if claimed, err := d.ClaimUnstartedTaskQueue(ctx, planID, 0, todoID, at.Add(-time.Minute), json.RawMessage(before), after, nil, at.Add(3*time.Second), gate); err != nil || !claimed {
		t.Fatalf("claim after leaving Someday = %v, %v", claimed, err)
	}
}

// QueueTodoRun refuses a put-off to-do: a later automatic queue write cannot create the contradictory
// queued-in-Someday state again. TakeTodoRun (an explicit takeover) still takes it out of Someday.
func TestQueueTodoRunRefusesPutOffTodo(t *testing.T) {
	d, ctx := open(t), t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	const todoID = "todo_putoff_run"
	until := at.Add(72 * time.Hour)
	createTodoState(t, d, todoID, at)
	if _, err := d.SetTodoSomeday(ctx, todoID, &until); err != nil {
		t.Fatal(err)
	}
	if _, err := d.QueueTodoRun(ctx, todoID, false, nil); !errors.Is(err, ErrTodoPutOff) {
		t.Fatalf("QueueTodoRun on put-off todo = %v, want ErrTodoPutOff", err)
	}
	if got := readTodoState(t, d, todoID).State; got.Lifecycle != "someday" || got.ExecutionState != "idle" {
		t.Fatalf("refused queue changed state: %+v", got)
	}
	row, run, err := d.TakeTodoRun(ctx, todoID, false, nil)
	if err != nil || row == nil || row.SomedayUntil != nil || run.RunEpoch != 1 {
		t.Fatalf("TakeTodoRun = %+v, %+v, %v", row, run, err)
	}
}

// An expired Someday mark no longer blocks a queued start: the mark only defers while its time is ahead.
func TestExpiredPutOffDoesNotBlockQueue(t *testing.T) {
	d, ctx := open(t), t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	const todoID = "todo_expired"
	createTodoState(t, d, todoID, at)
	// A mark whose time already passed (written directly: SetTodoSomeday refuses a past date from the API).
	if _, err := d.pool.Exec(ctx, `UPDATE todos SET someday_until = $2 WHERE id = $1`, todoID, at.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.QueueTodoRun(ctx, todoID, false, nil); err != nil {
		t.Fatalf("QueueTodoRun with expired mark: %v", err)
	}
	past, future := at.Add(-time.Second), at.Add(time.Second)
	if TodoPutOff(nil) || TodoPutOff(&past) || !TodoPutOff(&future) {
		t.Fatal("TodoPutOff must judge only a future mark as put off")
	}
}
