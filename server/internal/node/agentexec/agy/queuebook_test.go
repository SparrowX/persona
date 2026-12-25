package agy

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type stubQueueWatch struct {
	consumed atomic.Bool
}

func (w *stubQueueWatch) Consumed() bool { return w.consumed.Load() }

type fakeQueueHost struct {
	readFn   func(ctx context.Context, pane string) ([]string, error)
	openFn   func(id, pane, text string, at time.Time) QueueWatch
	notifyFn func()
}

func (h *fakeQueueHost) ReadQueuedLines(ctx context.Context, pane string) ([]string, error) {
	if h.readFn == nil {
		return nil, nil
	}
	return h.readFn(ctx, pane)
}

func (h *fakeQueueHost) OpenWatch(id, pane, text string, at time.Time) QueueWatch {
	if h.openFn == nil {
		return nil
	}
	return h.openFn(id, pane, text, at)
}

func (h *fakeQueueHost) Notify() {
	if h.notifyFn != nil {
		h.notifyFn()
	}
}

func waitBookIdle(t *testing.T, q *QueueBook) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := q.WaitIdle(ctx); err != nil {
		t.Fatalf("WaitIdle failed: %v", err)
	}
}

// Migrated from server/internal/node/agyqueue_test.go (TestAgyQueueEmptyIDDoesNotMatchOtherPanes).
func TestQueueBookEmptyIDDoesNotMatchOtherPanes(t *testing.T) {
	var q QueueBook
	q.byPane = map[string]*paneQueue{
		"%p1": {session: "", screenQueued: []string{"one..."}},
		"%p2": {session: "", screenQueued: []string{"two..."}},
	}
	if q.Has("", "%other", "") {
		t.Fatalf("Has(%q, %q, %q) = true, want false", "", "%other", "")
	}
	q.Clear("", "%p1")
	if !q.Has("", "%p2", "") {
		t.Fatalf("Clear(%q, %q) unexpectedly cleared unrelated pane %q", "", "%p1", "%p2")
	}
}

// Migrated from server/internal/node/agyqueue_test.go
// (TestAgyQueuedForConcurrentWatchAccess/concurrent_consume_prunes_screen_preview_once).
func TestQueueBookConcurrentConsumePrunesScreenPreviewOnce(t *testing.T) {
	var q QueueBook
	q.SetPollEvery(time.Hour)
	const pane = "%agy-dup"
	watch := &stubQueueWatch{}
	watch.consumed.Store(true)
	item := &queuedItem{
		text:  "run tests",
		watch: watch,
		at:    time.Now(),
	}
	p := &paneQueue{
		session:      "initial",
		tracked:      []*queuedItem{item},
		screenQueued: []string{"run tests...", "run tests..."},
		screenAt:     time.Now(),
		reading:      true, // keep background poll off so screenQueued stays deterministic
	}
	q.byPane = map[string]*paneQueue{pane: p}

	item.mu.Lock()
	unlock := sync.OnceFunc(item.mu.Unlock)
	var wg sync.WaitGroup
	defer func() {
		unlock()
		wg.Wait()
	}()

	sessionReached := func(want string) bool {
		q.mu.Lock()
		defer q.mu.Unlock()
		return p.session == want
	}
	waitSession := func(want string) {
		deadline := time.Now().Add(3 * time.Second)
		for !sessionReached(want) {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for caller %q to snapshot tracked items", want)
			}
			runtime.Gosched()
		}
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = q.ItemsFor(nil, pane, "snap-1", "")
	}()
	waitSession("snap-1")

	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = q.ItemsFor(nil, pane, "snap-2", "")
	}()
	waitSession("snap-2")

	unlock()
	wg.Wait()

	q.mu.Lock()
	defer q.mu.Unlock()
	if len(p.tracked) != 0 {
		t.Fatalf("p.tracked = %d, want 0", len(p.tracked))
	}
	if !slices.Equal(p.screenQueued, []string{"run tests..."}) {
		t.Fatalf("p.screenQueued = %q, want one remaining preview [\"run tests...\"]", p.screenQueued)
	}
}

// Migrated from server/internal/node/agyqueue_test.go
// (TestAgyQueuedForConcurrentWatchAccess/stale_consume_does_not_prune_recreated_queue).
func TestQueueBookStaleConsumeDoesNotPruneRecreatedQueue(t *testing.T) {
	var q QueueBook
	q.SetPollEvery(time.Hour)
	const pane = "%agy-recreate"
	oldWatch := &stubQueueWatch{}
	oldWatch.consumed.Store(true)
	oldItem := &queuedItem{
		text:  "run tests",
		watch: oldWatch,
		at:    time.Now(),
	}
	oldPane := &paneQueue{
		session:      "initial",
		tracked:      []*queuedItem{oldItem},
		screenQueued: []string{"run tests..."},
		screenAt:     time.Now(),
		reading:      true,
	}
	q.byPane = map[string]*paneQueue{pane: oldPane}

	oldItem.mu.Lock()
	unlockOld := sync.OnceFunc(oldItem.mu.Unlock)
	done := make(chan struct{})
	defer func() {
		unlockOld()
		<-done
	}()
	go func() {
		defer close(done)
		_ = q.ItemsFor(nil, pane, "snap-old", "")
	}()

	deadline := time.Now().Add(3 * time.Second)
	for {
		q.mu.Lock()
		reached := oldPane.session == "snap-old"
		q.mu.Unlock()
		if reached {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for stale caller to snapshot old tracked item")
		}
		runtime.Gosched()
	}

	q.Clear("snap-old", pane)
	q.Record(pane, "new-session", "", "run tests", &stubQueueWatch{}, []string{"run tests..."})
	q.mu.Lock()
	q.byPane[pane].reading = true
	q.mu.Unlock()

	unlockOld()
	<-done

	q.mu.Lock()
	defer q.mu.Unlock()
	cur := q.byPane[pane]
	if cur == nil || len(cur.tracked) != 1 || !slices.Equal(cur.screenQueued, []string{"run tests..."}) {
		t.Fatalf("recreated queue was unexpectedly modified by stale consumer: %+v", cur)
	}
}

func TestQueueBookInFlightPollDoesNotResurrectConsumedPrompt(t *testing.T) {
	var q QueueBook
	q.SetPollEvery(time.Hour)
	var clockMu sync.Mutex
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	q.SetClock(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	})

	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	release1 := sync.OnceFunc(func() { close(releaseFirst) })
	defer release1()
	secondEntered := make(chan struct{})
	releaseSecond := make(chan struct{})
	release2 := sync.OnceFunc(func() { close(releaseSecond) })
	defer release2()
	var reads, notifies atomic.Int32

	host := &fakeQueueHost{
		readFn: func(context.Context, string) ([]string, error) {
			switch reads.Add(1) {
			case 1:
				close(firstEntered)
				<-releaseFirst
				return []string{"Check the diff..."}, nil
			case 2:
				close(secondEntered)
				<-releaseSecond
				return []string{"Typed in TUI..."}, nil
			default:
				return nil, nil
			}
		},
		notifyFn: func() { notifies.Add(1) },
	}

	watch := &stubQueueWatch{}
	q.Record("%p1", "s1", "conv-a", "Check the diff when done", watch, []string{"Check the diff..."})
	clockMu.Lock()
	now = now.Add(2 * time.Hour)
	clockMu.Unlock()

	if got := q.ItemsFor(host, "%p1", "s1", "conv-a"); !slices.Equal(got, []string{"Check the diff when done"}) {
		t.Fatalf("initial ItemsFor = %q, want [Check the diff when done]", got)
	}
	<-firstEntered

	watch.consumed.Store(true)
	if got := q.ItemsFor(host, "%p1", "s1", "conv-a"); len(got) != 0 {
		t.Fatalf("ItemsFor after consume = %q, want empty", got)
	}

	release1()
	select {
	case <-secondEntered:
	case <-time.After(3 * time.Second):
		t.Fatalf("expected follow-up repoll after stale in-flight poll finished (reads=%d)", reads.Load())
	}
	if got := q.ItemsFor(host, "%p1", "s1", "conv-a"); len(got) != 0 {
		t.Fatalf("ItemsFor between stale poll #1 and repoll #2 = %q, want empty", got)
	}
	release2()
	waitBookIdle(t, &q)

	if got := q.ItemsFor(host, "%p1", "s1", "conv-a"); !slices.Equal(got, []string{"Typed in TUI..."}) {
		t.Fatalf("ItemsFor after repoll = %q, want [Typed in TUI...]", got)
	}
	if got := reads.Load(); got != 2 {
		t.Fatalf("ReadQueuedLines calls = %d, want 2", got)
	}
	if got := notifies.Load(); got != 1 {
		t.Fatalf("Notify calls = %d, want 1", got)
	}
}

func TestQueueBookInFlightPollDoesNotClobberFreshRecord(t *testing.T) {
	var q QueueBook
	q.SetPollEvery(time.Hour)

	entered := make(chan struct{})
	releaseCh := make(chan struct{})
	release := sync.OnceFunc(func() { close(releaseCh) })
	defer release()
	var notifies atomic.Int32

	host := &fakeQueueHost{
		readFn: func(context.Context, string) ([]string, error) {
			close(entered)
			<-releaseCh
			return nil, nil
		},
		notifyFn: func() { notifies.Add(1) },
	}

	if got := q.ItemsFor(host, "%p1", "s1", "conv-a"); len(got) != 0 {
		t.Fatalf("initial ItemsFor = %q, want empty", got)
	}
	<-entered

	q.Record("%p1", "s1", "conv-a", "Follow up prompt", &stubQueueWatch{}, []string{"Follow up...", "Typed locally..."})
	release()
	waitBookIdle(t, &q)

	if got := q.ItemsFor(host, "%p1", "s1", "conv-a"); !slices.Equal(got, []string{"Follow up prompt", "Typed locally..."}) {
		t.Fatalf("ItemsFor after stale empty poll = %q, want [Follow up prompt, Typed locally...]", got)
	}
	if got := notifies.Load(); got != 0 {
		t.Fatalf("stale poll must not notify, got %d calls", got)
	}
}

func TestQueueBookConversationSwitchFencesStalePollAndFirstBindPreserves(t *testing.T) {
	var q QueueBook
	q.SetPollEvery(time.Hour)

	// First conversation bind ("" -> conv-a) preserves already-recorded items.
	q.Record("%p1", "s1", "", "First queued prompt", &stubQueueWatch{}, []string{"First queued prompt..."})
	if !q.Has("s1", "%p1", "conv-a") {
		t.Fatal("Has should match before first conversation is bound")
	}
	if got := q.ItemsFor(nil, "%p1", "s1", "conv-a"); !slices.Equal(got, []string{"First queued prompt"}) {
		t.Fatalf("ItemsFor after initial bind = %q, want [First queued prompt]", got)
	}
	if q.Has("s-other", "%p1", "conv-a") {
		t.Fatal("Has matched wrong session id")
	}
	if q.Has("s1", "%p1", "conv-b") {
		t.Fatal("Has matched wrong conversation after conv-a bound")
	}

	// Start a poll for conv-a, then switch to conv-b before poll #1 finishes.
	q.Clear("s1", "%p1")
	poll1Entered := make(chan struct{})
	releasePoll1 := make(chan struct{})
	release1 := sync.OnceFunc(func() { close(releasePoll1) })
	defer release1()
	var reads atomic.Int32
	host := &fakeQueueHost{
		readFn: func(context.Context, string) ([]string, error) {
			if reads.Add(1) == 1 {
				close(poll1Entered)
				<-releasePoll1
				return []string{"Stale conv-a preview..."}, nil
			}
			return nil, nil
		},
	}

	_ = q.ItemsFor(host, "%p1", "s1", "conv-a")
	<-poll1Entered
	q.Record("%p1", "s1", "conv-a", "Prompt for conv-a", &stubQueueWatch{}, []string{"Prompt for conv-a..."})

	// Switch to conv-b while conv-a's poll is still in flight.
	if got := q.ItemsFor(host, "%p1", "s1", "conv-b"); len(got) != 0 {
		t.Fatalf("ItemsFor after switch to conv-b = %q, want empty", got)
	}
	release1()
	waitBookIdle(t, &q)
	if got := q.ItemsFor(host, "%p1", "s1", "conv-b"); len(got) != 0 {
		t.Fatalf("ItemsFor on conv-b after stale conv-a poll = %q, want empty", got)
	}

	// Recording on conv-b replaces any stale conv-a entries cleanly.
	q.Record("%p1", "s1", "conv-a", "Old conv A prompt", &stubQueueWatch{}, []string{"Old conv A prompt..."})
	if q.Has("s1", "%p1", "conv-b") {
		t.Fatal("Has(conv-b) = true while queue belongs to conv-a, want false")
	}
	q.Record("%p1", "s1", "conv-b", "New conv B prompt", &stubQueueWatch{}, []string{"New conv B prompt..."})
	if got := q.ItemsFor(nil, "%p1", "s1", "conv-b"); !slices.Equal(got, []string{"New conv B prompt"}) {
		t.Fatalf("ItemsFor after recording on conv-b = %q, want [New conv B prompt]", got)
	}
}

func TestQueueBookForgetPreservesReadingPaneUntilIdle(t *testing.T) {
	var q QueueBook
	q.SetPollEvery(time.Hour)

	entered := make(chan struct{})
	releaseCh := make(chan struct{})
	release := sync.OnceFunc(func() { close(releaseCh) })
	defer release()
	host := &fakeQueueHost{
		readFn: func(context.Context, string) ([]string, error) {
			close(entered)
			<-releaseCh
			return []string{"Queued while reading..."}, nil
		},
	}

	_ = q.ItemsFor(host, "%p-reading", "s1", "conv-1")
	<-entered
	q.Record("%p-idle", "s2", "conv-2", "Idle prompt", &stubQueueWatch{}, []string{"Idle prompt..."})
	q.Record("%p-live", "s3", "conv-3", "Live prompt", &stubQueueWatch{}, []string{"Live prompt..."})

	if !q.isPolling("%p-reading") {
		t.Fatalf("expected %q to report IsPolling=true", "%p-reading")
	}

	// Forget drops non-live idle panes, keeps live panes, and keeps non-live panes that are actively reading.
	q.Forget(map[string]bool{"%p-live": true})
	if q.Has("s2", "%p-idle", "conv-2") {
		t.Fatal("Forget did not remove non-live idle pane")
	}
	if !q.Has("s3", "%p-live", "conv-3") {
		t.Fatal("Forget removed live pane")
	}
	if !q.isPolling("%p-reading") {
		t.Fatal("Forget removed pane while reading")
	}

	release()
	waitBookIdle(t, &q)
	if q.isPolling("%p-reading") {
		t.Fatal("expected IsPolling=false after poll completed")
	}
	if !q.Has("s1", "%p-reading", "conv-1") {
		t.Fatal("expected completed poll result to remain until next Forget")
	}

	q.Forget(map[string]bool{"%p-live": true})
	if q.Has("s1", "%p-reading", "conv-1") {
		t.Fatal("Forget did not remove non-live pane after poll finished")
	}
}

func TestQueueBookPollErrorPreservesScreenAndResetsReading(t *testing.T) {
	var q QueueBook
	q.SetPollEvery(time.Hour)
	var clockMu sync.Mutex
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	q.SetClock(func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	})

	var notifies atomic.Int32
	host := &fakeQueueHost{
		readFn: func(context.Context, string) ([]string, error) {
			return nil, errors.New("pane read failed")
		},
		notifyFn: func() { notifies.Add(1) },
	}

	q.Record("%p1", "s1", "conv-1", "Keep me", &stubQueueWatch{}, []string{"Keep me...", "Also local..."})
	clockMu.Lock()
	now = now.Add(2 * time.Hour)
	clockMu.Unlock()

	_ = q.ItemsFor(host, "%p1", "s1", "conv-1")
	waitBookIdle(t, &q)

	if q.isPolling("%p1") {
		t.Fatal("IsPolling must reset to false after poll error")
	}
	if got := q.ItemsFor(nil, "%p1", "s1", "conv-1"); !slices.Equal(got, []string{"Keep me", "Also local..."}) {
		t.Fatalf("poll error clobbered screen snapshot: got %q", got)
	}
	if got := notifies.Load(); got != 0 {
		t.Fatalf("poll error must not notify, got %d calls", got)
	}
}

func TestQueueBookBoundariesAndNilHost(t *testing.T) {
	var q QueueBook
	// Empty pane is always a no-op.
	q.Record("", "s1", "c1", "ignored", nil, []string{"ignored..."})
	if got := q.ItemsFor(nil, "", "s1", "c1"); got != nil {
		t.Fatalf("ItemsFor empty pane = %q, want nil", got)
	}
	if q.Has("", "", "") {
		t.Fatal("Has empty args = true, want false")
	}
	// Clear with empty id and empty pane is safe on nil map.
	q.Clear("", "")
	q.Forget(nil)

	// Nil host never panics and still serves recorded items and consumption pruning.
	watch := &stubQueueWatch{}
	q.Record("%p1", "s1", "c1", "Prompt one", watch, []string{"Prompt one..."})
	if got := q.ItemsFor(nil, "%p1", "s1", "c1"); !slices.Equal(got, []string{"Prompt one"}) {
		t.Fatalf("ItemsFor with nil host = %q, want [Prompt one]", got)
	}
	watch.consumed.Store(true)
	if got := q.ItemsFor(nil, "%p1", "s1", "c1"); len(got) != 0 {
		t.Fatalf("ItemsFor after consume with nil host = %q, want empty", got)
	}
	if q.isPolling("%p1") {
		t.Fatal("nil host must not mark pane as reading")
	}
}

func TestQueueBookConcurrentRaceStress(t *testing.T) {
	var q QueueBook
	q.SetPollEvery(time.Millisecond)

	var watchesMu sync.Mutex
	var watches []*stubQueueWatch
	var pollCount atomic.Int32
	host := &fakeQueueHost{
		readFn: func(context.Context, string) ([]string, error) {
			if pollCount.Add(1)%3 == 0 {
				return nil, errors.New("transient read error")
			}
			return []string{"Queued preview..."}, nil
		},
		openFn: func(id, pane, text string, at time.Time) QueueWatch {
			w := &stubQueueWatch{}
			watchesMu.Lock()
			watches = append(watches, w)
			watchesMu.Unlock()
			return w
		},
		notifyFn: func() {
			// Re-entrant read from Notify must never deadlock.
			_ = q.Has("s1", "%p1", "c1")
		},
	}

	start := make(chan struct{})
	var wg sync.WaitGroup
	for g := range 6 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			<-start
			pane := "%p1"
			if worker%2 == 1 {
				pane = "%p2"
			}
			for i := range 25 {
				switch (worker + i) % 6 {
				case 0:
					q.Record(pane, "s1", "c1", "Queued preview full text", nil, []string{"Queued preview..."})
				case 1:
					_ = q.ItemsFor(host, pane, "s1", "c1")
				case 2:
					_ = q.Has("s1", pane, "c1")
				case 3:
					watchesMu.Lock()
					for _, w := range watches {
						w.consumed.Store(true)
					}
					watchesMu.Unlock()
				case 4:
					q.Forget(map[string]bool{"%p1": true})
				case 5:
					if i%5 == 0 {
						q.Clear("s1", pane)
					}
				}
			}
		}(g)
	}
	close(start)
	wg.Wait()
	waitBookIdle(t, &q)
}
