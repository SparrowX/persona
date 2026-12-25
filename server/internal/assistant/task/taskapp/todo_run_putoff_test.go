package taskapp

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"pgregory.net/rapid"
)

type putOffRunStore struct {
	row db.TodoStateRow
	err error
}

func (s putOffRunStore) ReadTodoState(context.Context, string) (db.TodoStateRow, error) {
	return s.row, s.err
}

// StartTodoRun refuses a start given a run while the to-do is put off to Someday (#39660): the queued
// start cannot launch a put-off to-do. The same run resumes once the mark is gone or expired.
func TestStartTodoRunRefusesPutOffTodo(t *testing.T) {
	now := time.Now()
	run := &db.TodoRun{ReopenEpoch: 0, RunEpoch: 2}
	for _, tc := range []struct {
		name  string
		until *time.Time
		want  error
	}{
		{"dated future", ptrTime(now.Add(72 * time.Hour)), db.ErrTodoPutOff},
		{"no date", ptrTime(db.SomedayNoDate), db.ErrTodoPutOff},
		{"expired mark", ptrTime(now.Add(-time.Hour)), nil},
		{"no mark", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := putOffRunStore{row: db.TodoStateRow{
				State:  db.TodoStateRecord{Lifecycle: "open", ExecutionState: "queued", RunEpoch: 2},
				Legacy: db.TodoStateLegacy{SomedayUntil: tc.until},
			}}
			got, err := StartTodoRun(t.Context(), store, "todo_fence", run, false)
			if tc.want != nil {
				if !errors.Is(err, tc.want) || got != nil {
					t.Fatalf("StartTodoRun = %v, %v; want ErrTodoPutOff", got, err)
				}
				return
			}
			if err != nil || got != run {
				t.Fatalf("StartTodoRun = %v, %v; want the run back", got, err)
			}
		})
	}
}

// The refusal holds for every run epoch and reopen epoch and never lets another error or stale run win:
// a stale run reports ErrTodoRunChanged first, and a closed to-do ErrTodoCompleted first.
func TestRapidStartTodoRunGateOrder(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		reopen := rapid.Int64Range(0, 5).Draw(t, "reopen")
		runEpoch := rapid.Int64Range(0, 5).Draw(t, "run")
		done := rapid.Bool().Draw(t, "done")
		putOff := rapid.Bool().Draw(t, "putOff")
		itsRun := &db.TodoRun{ReopenEpoch: reopen, RunEpoch: runEpoch}
		legacy := db.TodoStateLegacy{DoneAt: nil}
		if done {
			at := time.Now()
			legacy.DoneAt = &at
		}
		if putOff {
			until := time.Now().Add(time.Hour)
			legacy.SomedayUntil = &until
		}
		store := putOffRunStore{row: db.TodoStateRow{
			State:  db.TodoStateRecord{Lifecycle: "open", ExecutionState: "queued", ReopenEpoch: reopen, RunEpoch: runEpoch},
			Legacy: legacy,
		}}
		got, err := StartTodoRun(t.Context(), store, "todo", itsRun, false)
		switch {
		case done:
			if !errors.Is(err, db.ErrTodoCompleted) || got != nil {
				t.Fatalf("closed to-do run = %v, %v; want ErrTodoCompleted", got, err)
			}
		case putOff:
			if !errors.Is(err, db.ErrTodoPutOff) || got != nil {
				t.Fatalf("put-off to-do run = %v, %v; want ErrTodoPutOff", got, err)
			}
		default:
			if err != nil || got != itsRun {
				t.Fatalf("open to-do run = %v, %v; want the run", got, err)
			}
		}
	})
}

func ptrTime(t time.Time) *time.Time { return &t }
