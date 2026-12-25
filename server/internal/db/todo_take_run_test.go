package db

import (
	"errors"
	"testing"
	"time"
)

// A started plan that takes over a to-do put off to Someday takes it out of Someday with the write that queues its
// start (#39648); a later start of the same task leaves alone a mark put on since.
func TestTakeTodoRunLeavesSomeday(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	dated, noDate := at.Add(72*time.Hour), SomedayNoDate
	state := func(id string) TodoStateRecord { return readTodoState(t, d, id).State }
	mark := func(id string) *time.Time {
		t.Helper()
		row, err := d.GetTodo(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return row.SomedayUntil
	}
	for name, until := range map[string]*time.Time{"dated": &dated, "undated": &noDate} {
		t.Run(name, func(t *testing.T) {
			id := "take-" + name
			createTodoState(t, d, id, at)
			if _, err := d.SetTodoSomeday(ctx, id, until); err != nil {
				t.Fatal(err)
			}
			before, err := d.GetTodo(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			row, run, err := d.TakeTodoRun(ctx, id, false, nil)
			if err != nil || row == nil || row.SomedayUntil != nil || run.RunEpoch != 1 {
				t.Fatalf("take = %+v, %+v, %v", row, run, err)
			}
			want := TodoStateRecord{Lifecycle: "open", ExecutionState: "queued", RunEpoch: 1}
			if got := state(id); got != want || mark(id) != nil {
				t.Fatalf("taken over = %+v, mark %v; want %+v and none", got, mark(id), want)
			}
			if after, err := d.GetTodo(ctx, id); err != nil || !after.UpdatedAt.Equal(before.UpdatedAt) {
				t.Fatalf("leaving Someday read as an edit: %v, %v", after, err)
			}

			// put off again while the start waits: the queued start is cancelled with the mark (it must not launch while
			// the to-do is put off, #39660), and QueueTodoRun refuses a put-off to-do; the mark stays put.
			if _, err := d.SetTodoSomeday(ctx, id, until); err != nil {
				t.Fatal(err)
			}
			if got := state(id); got.Lifecycle != "someday" || got.ExecutionState != "idle" || !sameMoment(mark(id), until) {
				t.Fatalf("put off while queued = %+v, mark %v", got, mark(id))
			}
			if again, err := d.QueueTodoRun(ctx, id, false, &run); !errors.Is(err, ErrTodoPutOff) || again != (TodoRun{}) {
				t.Fatalf("queued start of put-off to-do = %+v, %v; want ErrTodoPutOff", again, err)
			}
			// Taking it out of Someday and retrying queues a fresh run, which can then fail as any other.
			if _, err := d.SetTodoSomeday(ctx, id, nil); err != nil {
				t.Fatal(err)
			}
			fresh, err := d.QueueTodoRun(ctx, id, false, &run)
			if err != nil || fresh.RunEpoch == run.RunEpoch {
				t.Fatalf("queued start after leaving Someday = %+v, %v", fresh, err)
			}
			if _, err := d.FailTodo(ctx, id, "Launch failed", at.Add(time.Minute), &fresh); err != nil {
				t.Fatal(err)
			}
			if got := state(id); got.Lifecycle != "open" || got.ExecutionState != "start_failed" {
				t.Fatalf("failed start = %+v", got)
			}
		})
	}

	t.Run("a start already queued", func(t *testing.T) {
		createTodoState(t, d, "take-queued", at)
		first, err := d.QueueTodoRun(ctx, "take-queued", false, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.SetTodoSomeday(ctx, "take-queued", &dated); err != nil {
			t.Fatal(err)
		}
		// Putting the queued to-do off cancelled that start: the takeover queues a new run in the same attempt.
		taken, run, err := d.TakeTodoRun(ctx, "take-queued", true, nil)
		if err != nil || run.RunEpoch != first.RunEpoch+1 || taken == nil || taken.SomedayUntil != nil {
			t.Fatalf("take = %+v, %+v, %v; want a fresh run over %+v", run, taken, err, first)
		}
		if got := state("take-queued"); got.Lifecycle != "open" || got.ExecutionState != "queued" || mark("take-queued") != nil {
			t.Fatalf("state = %+v, mark %v", got, mark("take-queued"))
		}
	})

	t.Run("nothing changes when the run cannot be queued", func(t *testing.T) {
		createTodoState(t, d, "take-stale", at)
		if _, err := d.SetTodoSomeday(ctx, "take-stale", &dated); err != nil {
			t.Fatal(err)
		}
		was := state("take-stale")
		if _, _, err := d.TakeTodoRun(ctx, "take-stale", false, &TodoRun{RunEpoch: 7}); !errors.Is(err, ErrTodoRunChanged) {
			t.Fatalf("stale take = %v", err)
		}
		if got := state("take-stale"); got != was || !sameMoment(mark("take-stale"), &dated) {
			t.Fatalf("a refused take left %+v, mark %v", got, mark("take-stale"))
		}
	})
}
