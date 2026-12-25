package rolepipeline

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// PipelineStore is the durable row surface the manager uses for collaboration pipelines.
type PipelineStore interface {
	TodoRolePipeline(ctx context.Context, todoID string) (*db.TodoRolePipelineRow, error)
	PutTodoRolePipeline(ctx context.Context, todoID string, pipeline json.RawMessage, expectedRevision int64, at time.Time) (*db.TodoRolePipelineRow, error)
	DeleteTodoRolePipeline(ctx context.Context, todoID string) error
}

// PipelineBatchStore reads several rows in one query.
type PipelineBatchStore interface {
	TodoRolePipelines(ctx context.Context, todoIDs []string) ([]*db.TodoRolePipelineRow, error)
}

// PipelineStoreHost exposes the manager's cache, store and notifications to the persistence functions.
type PipelineStoreHost interface {
	On(ctx context.Context) bool
	Store() PipelineStore
	Cached(todoID string) *assistantwire.RolePipeline
	SetCached(todoID string, p *assistantwire.RolePipeline)
	DropCached(todoID string)
	SaveCached(ctx context.Context, p *assistantwire.RolePipeline, expected int64) (*assistantwire.RolePipeline, error)
	ScheduleTimeout(ctx context.Context, todoID string, p *assistantwire.RolePipeline)
	Changed(ctx context.Context)
	Logf(format string, args ...any)
}

// LoadMissing reads and caches the persisted rows for ids, at most one batch query.
func LoadMissing(ctx context.Context, h PipelineStoreHost, ids []string) map[string]*assistantwire.RolePipeline {
	loaded := map[string]*assistantwire.RolePipeline{}
	if !h.On(ctx) || len(ids) == 0 {
		return loaded
	}
	st := h.Store()
	if st == nil {
		return loaded
	}
	var rows []*db.TodoRolePipelineRow
	if batch, ok := st.(PipelineBatchStore); ok {
		var err error
		if rows, err = batch.TodoRolePipelines(ctx, ids); err != nil {
			h.Logf("collaboration pipelines: read the list projection: %v", err)
			return loaded
		}
	} else {
		for _, id := range ids {
			if row, err := st.TodoRolePipeline(ctx, id); err == nil {
				rows = append(rows, row)
			}
		}
	}
	for _, row := range rows {
		if row == nil || row.TodoID == "" {
			continue
		}
		var p assistantwire.RolePipeline
		if json.Unmarshal(row.Pipeline, &p) != nil {
			continue
		}
		p.Revision = row.Revision
		loaded[row.TodoID] = cacheLoaded(ctx, h, row.TodoID, &p)
	}
	return loaded
}

// Load reads the cached document, or the store row once; a missing document is (nil, nil).
func Load(ctx context.Context, h PipelineStoreHost, todoID string) (*assistantwire.RolePipeline, error) {
	if !h.On(ctx) {
		return nil, nil
	}
	if p := h.Cached(todoID); p != nil {
		return p, nil
	}
	p, err := loadStoredPipeline(ctx, h.Store(), todoID)
	if err != nil || p == nil {
		return nil, err
	}
	return cacheLoaded(ctx, h, todoID, p), nil
}

// A concurrent writer may have published a newer row, and scheduling can settle overdue seats synchronously.
func cacheLoaded(ctx context.Context, h PipelineStoreHost, todoID string, p *assistantwire.RolePipeline) *assistantwire.RolePipeline {
	h.SetCached(todoID, p)
	current := h.Cached(todoID)
	if current != nil && ParallelStageActive(current, current.Current) {
		h.ScheduleTimeout(ctx, todoID, current)
		return h.Cached(todoID)
	}
	return current
}

// LoadReadOnly reads the pipeline snapshot without writing the cache, scheduling a seat timer or settling overdue
// seats. Preflight validation and pure plans use it so a refused review has no side effects.
func LoadReadOnly(ctx context.Context, h PipelineStoreHost, todoID string) (*assistantwire.RolePipeline, error) {
	if !h.On(ctx) {
		return nil, nil
	}
	if p := h.Cached(todoID); p != nil {
		return p, nil
	}
	return loadStoredPipeline(ctx, h.Store(), todoID)
}

// loadStoredPipeline bypasses the manager cache. Callers that require a
// confirmed absence must supply a live store and check the returned error.
func loadStoredPipeline(ctx context.Context, st PipelineStore, todoID string) (*assistantwire.RolePipeline, error) {
	if st == nil {
		return nil, nil
	}
	row, err := st.TodoRolePipeline(ctx, todoID)
	if errors.Is(err, db.ErrTodoRolePipelineNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, errors.New("pipeline read returned neither a row nor a not-found result")
	}
	var p assistantwire.RolePipeline
	if err := json.Unmarshal(row.Pipeline, &p); err != nil {
		return nil, err
	}
	p.Revision = row.Revision
	return &p, nil
}

// Save writes with compare-and-set on expected revision and returns the new revision.
func Save(ctx context.Context, h PipelineStoreHost, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
	p.UpdatedAt = now
	if st := h.Store(); st != nil {
		data, err := json.Marshal(p)
		if err != nil {
			return nil, err
		}
		row, err := st.PutTodoRolePipeline(ctx, string(p.TodoID), data, expected, now)
		if err != nil {
			// Any failed write leaves the cached copy uncertain; drop it so the next read reloads the stored row.
			h.DropCached(string(p.TodoID))
			if errors.Is(err, db.ErrTodoRolePipelineConflict) {
				return nil, ErrConflict
			}
			return nil, err
		}
		p.Revision = row.Revision
	} else {
		saved, err := h.SaveCached(ctx, p, expected)
		if err != nil {
			return nil, err
		}
		h.Changed(ctx)
		return saved, nil
	}
	h.SetCached(string(p.TodoID), p)
	h.Changed(ctx)
	return Clone(p), nil
}

// ErrTargetSessionNotLinked reports that the target session is no longer actively linked to the open task
// (or its link generation changed) at the atomic send-commit boundary.
var ErrTargetSessionNotLinked = errors.New("target Agent session is no longer linked to this task")

// SaveIfAgentLinked commits the pipeline CAS while verifying active task-agent ownership (and generation) in the
// same database transaction when the store supports it. Callers holding a task membership write lock notify Changed
// after releasing that lock.
func SaveIfAgentLinked(ctx context.Context, h PipelineStoreHost, p *assistantwire.RolePipeline, expected int64,
	machine, session string, linkedAt, now time.Time) (*assistantwire.RolePipeline, error) {
	p.UpdatedAt = now
	if st := h.Store(); st != nil {
		data, err := json.Marshal(p)
		if err != nil {
			return nil, err
		}
		var row *db.TodoRolePipelineRow
		if guarded, ok := st.(interface {
			PutTodoRolePipelineIfAgentLinked(context.Context, string, string, string, time.Time, json.RawMessage, int64, time.Time) (*db.TodoRolePipelineRow, error)
		}); ok {
			row, err = guarded.PutTodoRolePipelineIfAgentLinked(ctx, string(p.TodoID), machine, session, linkedAt, data, expected, now)
		} else {
			row, err = st.PutTodoRolePipeline(ctx, string(p.TodoID), data, expected, now)
		}
		if errors.Is(err, db.ErrTodoAgentNotLinked) || errors.Is(err, db.ErrTodoNotFound) {
			return nil, ErrTargetSessionNotLinked
		}
		if errors.Is(err, db.ErrTodoRolePipelineConflict) {
			h.DropCached(string(p.TodoID))
			return nil, ErrConflict
		}
		if err != nil {
			return nil, err
		}
		p.Revision = row.Revision
		h.SetCached(string(p.TodoID), p)
		return Clone(p), nil
	}
	return h.SaveCached(ctx, p, expected)
}

// ActiveLinkTime returns the link timestamp of the first matching active entry.
func ActiveLinkTime[T any](items []T, match func(T) (time.Time, bool)) (time.Time, bool) {
	for _, item := range items {
		if at, ok := match(item); ok {
			return at, true
		}
	}
	return time.Time{}, false
}

// CommitIfTargetLinked runs target ownership verification and conditional pipeline CAS under the caller's task
// membership write lock, firing onChanged only after releasing that lock.
func CommitIfTargetLinked(ctx context.Context, h PipelineStoreHost, lock, unlock func(),
	verify func() (time.Time, bool, bool), p *assistantwire.RolePipeline, expected int64,
	machine, session string, linkedAt, now time.Time, onChanged func(context.Context)) (*assistantwire.RolePipeline, error) {
	lock()
	at, owned, known := verify()
	if !known || !owned || !linkedAt.IsZero() && !SameLinkTime(at, linkedAt) {
		unlock()
		return nil, ErrTargetSessionNotLinked
	}
	saved, err := SaveIfAgentLinked(ctx, h, p, expected, machine, session, linkedAt, now)
	unlock()
	if err == nil && onChanged != nil {
		onChanged(ctx)
	}
	return saved, err
}

// ReleaseMatching releases every matching producer item and joins all errors.
func ReleaseMatching[T any](items []T, match func(T) bool, release func(T) error) error {
	var errs []error
	for _, item := range items {
		if match(item) {
			if err := release(item); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// Delete removes a to-do's pipeline row and cached copy.
func Delete(ctx context.Context, h PipelineStoreHost, todoID string) {
	if st := h.Store(); st != nil {
		if err := st.DeleteTodoRolePipeline(ctx, todoID); err != nil {
			h.Logf("task %s: deleting its collaboration pipeline: %v", todoID, err)
		}
	}
	h.DropCached(todoID)
}

// CleanupCached implements the in-memory compare-and-set branch for a manager without a durable store.
func CleanupCached(cur *assistantwire.RolePipeline, p *assistantwire.RolePipeline, expected int64) (*assistantwire.RolePipeline, error) {
	if expected == 0 && cur != nil || expected != 0 && (cur == nil || cur.Revision != expected) {
		return nil, ErrConflict
	}
	p.Revision = expected + 1
	return Clone(p), nil
}
