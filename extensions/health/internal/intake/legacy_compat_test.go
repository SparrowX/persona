package intake

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func enabledWaterSettings() Settings {
	settings := DefaultSettings()
	settings.Water.Remind = true
	return settings
}

func seedLegacyOccurrence(t *testing.T, env *testEnv, mutate func(*ReminderOccurrence, *ReminderState)) (ReminderOccurrence, ReminderState) {
	t.Helper()
	ctx := t.Context()
	settings := enabledWaterSettings()
	env.store.mu.Lock()
	env.store.settings = settings
	env.store.mu.Unlock()

	items, err := env.intake.Items(ctx)
	if err != nil {
		t.Fatal(err)
	}
	now := env.clock.Now()
	occ := ReminderOccurrence{
		Ref:            "ref-test-1",
		LegacyID:       "water-1700000000000",
		Installation:   "install-1",
		IssuedAt:       now,
		ExpiresAt:      now.Add(time.Hour),
		SettingsHash:   waterSettingsRevision(settings.Water),
		ItemsRevision:  items.Revision,
		AllowedActions: []ReminderAction{ReminderDrink, ReminderLog, ReminderSnooze},
		PresetAmount:   AmountFromTenths(2500),
		State:          OccurrencePending,
	}
	state := ReminderState{Installation: "install-1", Occurrences: map[string]ReminderOccurrence{}}
	if mutate != nil {
		mutate(&occ, &state)
	}
	state.Occurrences[occ.Ref] = occ
	env.store.mu.Lock()
	env.store.reminder = state
	env.store.mu.Unlock()
	return occ, state
}

func TestCompatLegacyReminderRequiresProvableOccurrence(t *testing.T) {
	env := newTestEnv(t, time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC), time.UTC)

	// Unknown id: no occurrence exists.
	if _, err := env.intake.CompatLegacyReminder(t.Context(), ReminderResponse{
		ReminderID: "water-unknown", Action: ReminderDrink,
	}); !errors.Is(err, ErrReminderRefresh) {
		t.Fatalf("unknown id err = %v, want ErrReminderRefresh", err)
	}

	// Valid unconsumed occurrence, addressed by legacy id.
	seedLegacyOccurrence(t, env, nil)
	result, err := env.intake.CompatLegacyReminder(t.Context(), ReminderResponse{
		ReminderID: "water-1700000000000", Action: ReminderDrink,
	})
	if err != nil {
		t.Fatalf("valid occurrence: %v", err)
	}
	if result.Changed != true {
		t.Fatalf("drink did not change totals: %+v", result)
	}

	// Repeated click after consumption must ask for refresh, not log twice.
	if _, err := env.intake.CompatLegacyReminder(t.Context(), ReminderResponse{
		ReminderID: "water-1700000000000", Action: ReminderDrink,
	}); !errors.Is(err, ErrReminderRefresh) {
		t.Fatalf("consumed occurrence err = %v, want refresh", err)
	}
	entries := env.store.entries
	if len(entries) != 1 {
		t.Fatalf("entries after repeated click = %d, want 1", len(entries))
	}
}

func TestCompatLegacyReminderRefreshForInvalidStates(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*ReminderOccurrence, *ReminderState)
	}{
		{"consumed", func(o *ReminderOccurrence, _ *ReminderState) { o.State = OccurrenceConsumed }},
		{"superseded", func(o *ReminderOccurrence, _ *ReminderState) { o.State = OccurrenceSuperseded }},
		{"expired", func(o *ReminderOccurrence, _ *ReminderState) {
			o.ExpiresAt = time.Date(2026, 12, 23, 9, 59, 0, 0, time.UTC)
		}},
		{"wrong installation", func(o *ReminderOccurrence, _ *ReminderState) { o.Installation = "other" }},
		{"settings changed", func(o *ReminderOccurrence, _ *ReminderState) { o.SettingsHash = "stale" }},
		{"action not allowed", func(o *ReminderOccurrence, _ *ReminderState) { o.AllowedActions = []ReminderAction{ReminderSnooze} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnv(t, time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC), time.UTC)
			seedLegacyOccurrence(t, env, tc.mutate)
			_, err := env.intake.CompatLegacyReminder(t.Context(), ReminderResponse{
				ReminderID: "ref-test-1", Action: ReminderDrink,
			})
			if !errors.Is(err, ErrReminderRefresh) {
				t.Fatalf("err = %v, want refresh", err)
			}
		})
	}
}

func TestCompatLegacyReminderLogAndSnooze(t *testing.T) {
	env := newTestEnv(t, time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC), time.UTC)
	seedLegacyOccurrence(t, env, nil)
	result, err := env.intake.CompatLegacyReminder(t.Context(), ReminderResponse{
		ReminderID: "ref-test-1", Action: ReminderLog, Amount: "350",
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Entry.Amount.Float64() != 350 {
		t.Fatalf("logged amount = %v, want 350", result.Entry.Amount.Float64())
	}

	// A snooze occurrence issued after the log carries the current reminder
	// fingerprint (logging water advances Last), so it must validate.
	items, err := env.intake.Items(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	reminder, err := env.store.LoadReminder(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	env.store.mu.Lock()
	env.store.reminder.Occurrences["ref-snooze"] = ReminderOccurrence{
		Ref: "ref-snooze", LegacyID: "water-snooze", Installation: reminder.Installation,
		ExpiresAt: env.clock.Now().Add(time.Hour), SettingsHash: waterSettingsRevision(enabledWaterSettings().Water),
		ItemsRevision: items.Revision, ReminderLast: reminder.Last, ReminderSnooze: reminder.Snooze,
		AllowedActions: []ReminderAction{ReminderSnooze}, State: OccurrencePending,
	}
	env.store.mu.Unlock()
	snoozed, err := env.intake.CompatLegacyReminder(t.Context(), ReminderResponse{
		ReminderID: "water-snooze", Action: ReminderSnooze,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !snoozed.Snoozed {
		t.Fatalf("snooze result = %+v", snoozed)
	}
}

func TestSendAllowedGateSkipsRoundsAndResumes(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	clock := &testClock{now: now}
	store := newFakeStore(clock)
	store.settings = DefaultSettings()
	store.settings.Water.Remind = true
	notifier := &fakeNotifier{result: DeliveryResult{OK: true, DevicesKnown: true, Devices: 1}}

	// The loop polls the gate concurrently, so the test flips it atomically.
	var allowed atomic.Bool
	intake, err := New(Options{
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

	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { intake.RunUntil(ctx, stop); close(done) }()

	time.Sleep(30 * time.Millisecond)
	if calls := notifier.notifications(); len(calls) != 0 {
		t.Fatalf("disabled gate sent %d notifications", len(calls))
	}
	// Disabled rounds must not claim, expire or consume the persisted occurrence.
	disabled, err := store.LoadReminder(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if disabled.Pending == nil {
		t.Fatal("pending reminder was consumed while gate disabled")
	}
	if occ := disabled.Occurrences["ref-pending"]; occ.State != OccurrencePending {
		t.Fatalf("occurrence state = %q while disabled, want pending", occ.State)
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
		t.Fatalf("after enable notifications = %d, want 1", len(calls))
	}

	close(stop)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("loop did not stop")
	}
}
