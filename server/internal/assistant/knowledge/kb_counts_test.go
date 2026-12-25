package knowledge

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kb"
)

// A slow first count scan must not block stats requests, must coalesce concurrent requests into one scan, and must
// leave the response explicitly pending until a real count snapshot exists.
func TestKBStatsCountsPendingSingleflightAndLatency(t *testing.T) {
	s := kbServiceOn(t, newFakeHub(), newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)

	// Keep the unrelated disk walk out of this test's heavy-disk lock.
	s.kbDisk.mu.Lock()
	s.kbDisk.dir = e.Store.Dir
	s.kbDisk.at = time.Now()
	s.kbDisk.mu.Unlock()

	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	var calls atomic.Int32
	s.kbCounts.measureFn = func(ctx context.Context, _ *kb.Engine, _ func(context.Context) error) (map[string]int, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		select {
		case <-release:
			return map[string]int{}, nil // a real empty archive: ready zero, distinct from pending zero
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	first, err := s.kbStats(context.Background(), e, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if first.CountsReady || !first.CountsPending || first.Entries.Total != 0 {
		t.Fatalf("cold counts = ready %v pending %v total %d", first.CountsReady, first.CountsPending, first.Entries.Total)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("background count scan did not start")
	}

	const readers = 12
	var wg sync.WaitGroup
	errs := make(chan error, readers)
	maxLatency := make(chan time.Duration, readers)
	barrier := make(chan struct{})
	for range readers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-barrier
			at := time.Now()
			out, err := s.kbStats(context.Background(), e, time.Now())
			maxLatency <- time.Since(at)
			if err != nil {
				errs <- err
				return
			}
			if out.CountsReady || !out.CountsPending {
				errs <- fmt.Errorf("in-flight response ready=%v pending=%v", out.CountsReady, out.CountsPending)
			}
		}()
	}
	close(barrier)
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("stats requests blocked behind the in-flight count scan")
	}
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent stats: %v", err)
		}
	}
	close(maxLatency)
	var slowest time.Duration
	for d := range maxLatency {
		if d > slowest {
			slowest = d
		}
	}
	if slowest > 20*time.Millisecond {
		t.Fatalf("slowest O(1) stats request took %v, want <= 20ms", slowest)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("concurrent count scans = %d, want 1", got)
	}

	unblock()
	waitKBCountsRefresh(t, s)
	ready, err := s.kbStats(context.Background(), e, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !ready.CountsReady || ready.CountsPending {
		t.Fatalf("completed counts = ready %v pending %v", ready.CountsReady, ready.CountsPending)
	}
	if ready.Entries.Total != 0 {
		t.Fatalf("a genuine empty archive counted %d, want 0", ready.Entries.Total)
	}
}
