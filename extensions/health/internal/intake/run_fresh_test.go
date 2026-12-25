package intake

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// TestFreshRunInstancePreservesSendGate ensures drain/resume and extension
// reassembly keep the host suppression gate on the replacement instance, so a
// disabled/standby/quiet Health host still cannot send reminders.
func TestFreshRunInstancePreservesSendGate(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	clock := &testClock{now: now}
	store := newFakeStore(clock)
	store.settings = DefaultSettings()
	store.settings.Water.Remind = true
	notifier := &fakeNotifier{result: DeliveryResult{OK: true, DevicesKnown: true, Devices: 1}}

	// The gate is polled by the running loop, so the test flips it atomically.
	var allowed atomic.Bool
	original, err := New(Options{
		Store: store, Notifier: notifier, Clock: clock, Location: time.UTC, Locale: "en",
		SendAllowed:      func(context.Context) bool { return allowed.Load() },
		GatePollInterval: 5 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	store.reminder = ReminderState{
		Installation: "install-1",
		Last:         now,
		Pending: &PendingReminder{
			OccurrenceID: "water-pending", OccurrenceRef: "ref-pending",
			RetryAt: now.Add(-time.Minute),
		},
		Occurrences: map[string]ReminderOccurrence{
			"ref-pending": {
				Ref: "ref-pending", LegacyID: "water-pending", Installation: "install-1",
				ExpiresAt: now.Add(time.Hour), State: OccurrencePending,
			},
		},
	}
	store.mu.Unlock()

	fresh := original.FreshRunInstance()
	if fresh == nil {
		t.Fatal("FreshRunInstance returned nil")
	}
	if fresh.sendAllowed == nil {
		t.Fatal("FreshRunInstance dropped sendAllowed gate")
	}
	if fresh.gatePoll != 5*time.Millisecond {
		t.Fatalf("gatePoll = %v, want 5ms", fresh.gatePoll)
	}
	if fresh.sendAllowed(ctx) != allowed.Load() {
		t.Fatal("fresh gate did not preserve the suppressed state")
	}

	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { fresh.RunUntil(ctx, stop); close(done) }()

	time.Sleep(30 * time.Millisecond)
	if calls := notifier.notifications(); len(calls) != 0 {
		t.Fatalf("fresh instance sent %d notifications while suppressed", len(calls))
	}
	state, err := store.LoadReminder(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if state.Pending == nil || state.Occurrences["ref-pending"].State != OccurrencePending {
		t.Fatal("suppressed fresh round consumed the pending occurrence")
	}

	allowed.Store(true)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(notifier.notifications()) > 0 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if calls := notifier.notifications(); len(calls) != 1 {
		t.Fatalf("after resume notifications = %d, want 1", len(calls))
	}

	close(stop)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("fresh loop did not stop")
	}
}

type runCountingStore struct {
	*fakeStore
	reminderLoads atomic.Int32
}

func (s *runCountingStore) LoadReminder(ctx context.Context) (ReminderState, error) {
	s.reminderLoads.Add(1)
	return s.fakeStore.LoadReminder(ctx)
}

func waitReminderLoad(t *testing.T, store *runCountingStore, after int32) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for store.reminderLoads.Load() <= after {
		if time.Now().After(deadline) {
			t.Fatal("Run did not read reminder state")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestRunOnceAndFreshInstanceAfterGenerationStop(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	env := newTestEnv(t, now, time.UTC)
	store := &runCountingStore{fakeStore: env.store}
	env.intake.store = store

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		env.intake.RunUntil(ctx, stop)
		close(done)
	}()
	waitReminderLoad(t, store, 0)
	close(stop)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("first Run did not observe stop")
	}

	before := store.reminderLoads.Load()
	again := make(chan struct{})
	go func() {
		env.intake.RunUntil(ctx, make(chan struct{}))
		close(again)
	}()
	select {
	case <-again:
	case <-time.After(5 * time.Second):
		t.Fatal("exhausted one-shot Run did not return")
	}
	if got := store.reminderLoads.Load(); got != before {
		t.Fatalf("reused Run performed work: loads %d -> %d", before, got)
	}

	fresh := env.intake.FreshRunInstance()
	if fresh == nil || fresh == env.intake {
		t.Fatalf("FreshRunInstance = %p, want a new instance", fresh)
	}
	freshStop := make(chan struct{})
	freshDone := make(chan struct{})
	go func() {
		fresh.RunUntil(ctx, freshStop)
		close(freshDone)
	}()
	waitReminderLoad(t, store, before)
	close(freshStop)
	select {
	case <-freshDone:
	case <-time.After(5 * time.Second):
		t.Fatal("fresh Run did not observe stop")
	}
}
