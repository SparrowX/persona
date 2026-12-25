package spacestore

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

type drainStubRepo struct {
	mu         sync.Mutex
	roles      []db.PoolRole
	onSpaceDoc func(ctx context.Context, slug string) (db.SpaceDoc, error)
}

func (r *drainStubRepo) record(ctx context.Context) {
	r.mu.Lock()
	r.roles = append(r.roles, db.PoolRoleFromContext(ctx))
	r.mu.Unlock()
}

func (r *drainStubRepo) SpaceDoc(ctx context.Context, slug string) (db.SpaceDoc, error) {
	r.record(ctx)
	if r.onSpaceDoc != nil {
		return r.onSpaceDoc(ctx, slug)
	}
	return db.SpaceDoc{Slug: slug, Revision: 1, Digest: "synthetic-digest"}, nil
}

func (r *drainStubRepo) InitSpaceDoc(context.Context, db.SpaceDoc) (db.SpaceDoc, error) {
	return db.SpaceDoc{}, nil
}

func (r *drainStubRepo) ChangeSpaceDoc(context.Context, db.SpaceDoc, db.SpaceDoc, string, string) (db.SpaceDoc, error) {
	return db.SpaceDoc{}, nil
}

func (r *drainStubRepo) MergeSpaceDoc(context.Context, db.SpaceDoc, db.SpaceDoc, db.SpaceDoc) (db.SpaceDoc, error) {
	return db.SpaceDoc{}, nil
}

func (r *drainStubRepo) SpaceDocHistory(context.Context, string) ([]db.SpaceDoc, error) {
	return nil, nil
}

func (r *drainStubRepo) SpaceNodeSync(context.Context, string, string) (string, error) {
	return "", nil
}

func (r *drainStubRepo) MarkSpaceSynced(context.Context, db.SpaceDoc, string) error { return nil }
func (r *drainStubRepo) Setting(context.Context, string, any) (bool, error)         { return false, nil }
func (r *drainStubRepo) PutSetting(context.Context, string, any) error              { return nil }
func (r *drainStubRepo) UpdateSetting(_ context.Context, _ string, fn func(json.RawMessage) (json.RawMessage, error)) (json.RawMessage, error) {
	return fn(nil)
}

type drainStubFleet struct {
	mu    sync.Mutex
	roles []db.PoolRole
}

func (f *drainStubFleet) record(ctx context.Context) {
	f.mu.Lock()
	f.roles = append(f.roles, db.PoolRoleFromContext(ctx))
	f.mu.Unlock()
}

func (f *drainStubFleet) Directory(ctx context.Context, slug string) string {
	f.record(ctx)
	return "tracks/" + slug
}

func (f *drainStubFleet) Template(context.Context, string) string { return "" }

func (f *drainStubFleet) Machines(ctx context.Context, _ string) (string, []w.Device, []string, bool, error) {
	f.record(ctx)
	return "", nil, nil, false, nil
}

func (f *drainStubFleet) Controlled(context.Context, string) bool { return true }
func (f *drainStubFleet) Original(context.Context, string) bool   { return false }
func (f *drainStubFleet) Announced(string) bool                   { return true }
func (f *drainStubFleet) Call(context.Context, string, w.SpaceMDCall) (w.SpaceMD, error) {
	return w.SpaceMD{}, nil
}
func (f *drainStubFleet) Prepare(context.Context, string, string) error { return nil }

func TestDrainUsesBackgroundPoolContext(t *testing.T) {
	repo := &drainStubRepo{}
	fl := &drainStubFleet{}
	s := New(t.Context(), repo, fl, t.Logf)

	s.Signal("synthetic-space-bg", true)
	waitCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := s.Wait(waitCtx, "synthetic-space-bg"); err != nil {
		t.Fatalf("Wait: %v", err)
	}

	if len(repo.roles) == 0 {
		t.Fatal("expected SpaceDoc call during drain")
	}
	for i, role := range repo.roles {
		if role != db.PoolBackground {
			t.Fatalf("repo call %d used pool role %q, want %q", i, role, db.PoolBackground)
		}
	}
	if len(fl.roles) == 0 {
		t.Fatal("expected Fleet calls during drain")
	}
	for i, role := range fl.roles {
		if role != db.PoolBackground {
			t.Fatalf("fleet call %d used pool role %q, want %q", i, role, db.PoolBackground)
		}
	}

	// Foreground callers keep their request pool role.
	repo.mu.Lock()
	repo.roles = nil
	repo.mu.Unlock()
	s.BeforePrepare(db.WithRole(t.Context(), db.PoolForeground), "synthetic-space-fg", "node-a")
	if len(repo.roles) != 1 || repo.roles[0] != db.PoolForeground {
		t.Fatalf("BeforePrepare roles = %v, want [%q]", repo.roles, db.PoolForeground)
	}
}

func TestDrainBoundsMultiSlugConcurrency(t *testing.T) {
	const totalSlugs = 6
	started := make(chan string, totalSlugs)
	release := make(chan struct{})
	var inFlight, maxInFlight, completed atomic.Int32
	var wrongRole atomic.Int32

	repo := &drainStubRepo{
		onSpaceDoc: func(ctx context.Context, slug string) (db.SpaceDoc, error) {
			if db.PoolRoleFromContext(ctx) != db.PoolBackground {
				wrongRole.Add(1)
			}
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			started <- slug
			select {
			case <-release:
			case <-ctx.Done():
			}
			inFlight.Add(-1)
			completed.Add(1)
			return db.SpaceDoc{Slug: slug, Revision: 1, Digest: "synthetic-digest"}, nil
		},
	}
	fl := &drainStubFleet{}
	s := New(t.Context(), repo, fl, t.Logf)

	slugs := make([]string, totalSlugs)
	for i := range totalSlugs {
		slugs[i] = fmt.Sprintf("synthetic-space-%d", i)
		s.Signal(slugs[i], true)
	}

	waitCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// Exactly maxDrainConcurrency workers should enter SpaceDoc while the rest wait.
	for range maxDrainConcurrency {
		select {
		case <-started:
		case <-waitCtx.Done():
			t.Fatalf("timed out waiting for initial %d workers", maxDrainConcurrency)
		}
	}
	for range 32 {
		runtime.Gosched()
	}
	select {
	case extra := <-started:
		t.Fatalf("slug %q started while %d workers already held all slots", extra, maxDrainConcurrency)
	default:
	}

	// Releasing one worker allows one queued slug to proceed without exceeding the limit.
	release <- struct{}{}
	select {
	case <-started:
	case <-waitCtx.Done():
		t.Fatal("timed out waiting for next queued slug after slot release")
	}

	close(release)
	for _, sl := range slugs {
		if err := s.Wait(waitCtx, sl); err != nil {
			t.Fatalf("Wait(%s): %v", sl, err)
		}
	}
	if got := completed.Load(); got != totalSlugs {
		t.Fatalf("completed = %d, want %d", got, totalSlugs)
	}
	if got := maxInFlight.Load(); got != maxDrainConcurrency {
		t.Fatalf("max concurrent drain workers = %d, want %d", got, maxDrainConcurrency)
	}
	if got := wrongRole.Load(); got != 0 {
		t.Fatalf("non-background pool calls = %d, want 0", got)
	}
}

func TestDrainCancelsCleanlyWhileWaitingForSlot(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	started := make(chan string, 3)
	release := make(chan struct{})
	repo := &drainStubRepo{
		onSpaceDoc: func(callCtx context.Context, slug string) (db.SpaceDoc, error) {
			started <- slug
			select {
			case <-release:
			case <-callCtx.Done():
				return db.SpaceDoc{}, callCtx.Err()
			}
			return db.SpaceDoc{Slug: slug, Revision: 1, Digest: "synthetic-digest"}, nil
		},
	}
	s := New(ctx, repo, &drainStubFleet{}, t.Logf)

	slugs := []string{"cancel-space-0", "cancel-space-1", "cancel-space-2"}
	for _, sl := range slugs {
		s.Signal(sl, true)
	}

	waitCtx, waitCancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer waitCancel()
	for range maxDrainConcurrency {
		select {
		case <-started:
		case <-waitCtx.Done():
			t.Fatal("timed out waiting for active drain workers")
		}
	}
	cancel()
	close(release)

	for _, sl := range slugs {
		if err := s.Wait(waitCtx, sl); err != nil {
			t.Fatalf("Wait(%s) after cancel: %v", sl, err)
		}
	}
}
