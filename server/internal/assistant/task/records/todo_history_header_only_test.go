package records

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

type spyTodoReader struct {
	calls int
	rows  []db.TodoDetail
}

func (s *spyTodoReader) TodoDetailsByID(_ context.Context, _ []string) ([]db.TodoDetail, error) {
	s.calls++
	return s.rows, nil
}

func TestTodoHistoryBatchLockedHeaderOnlySkipsReader(t *testing.T) {
	spy := &spyTodoReader{
		rows: []db.TodoDetail{{ID: "todo_cold", Notes: "cold notes payload"}},
	}
	h := NewTodoHistory(spy, func(db.TodoSupervisionRow) *struct{} { return &struct{}{} })
	if !h.Index("todo_cold", time.Now().Add(-30*24*time.Hour)) {
		t.Fatal("expected cold index to accept old terminal row")
	}

	var mu sync.RWMutex
	mu.RLock()
	batch, err := h.BatchLocked(WithHeaderOnly(context.Background()), &mu, nil, nil)
	mu.RUnlock()
	if err != nil {
		t.Fatalf("HeaderOnly BatchLocked: %v", err)
	}
	if batch != nil || spy.calls != 0 {
		t.Fatalf("HeaderOnly BatchLocked called reader %d times (batch=%v), want 0 and nil", spy.calls, batch)
	}

	mu.RLock()
	batch, err = h.BatchLocked(context.Background(), &mu, nil, nil)
	mu.RUnlock()
	if err != nil {
		t.Fatalf("full BatchLocked: %v", err)
	}
	if spy.calls != 1 || batch["todo_cold"] == nil || batch["todo_cold"].notes != "cold notes payload" {
		t.Fatalf("full BatchLocked calls=%d batch=%+v, want 1 call with notes", spy.calls, batch)
	}
}
