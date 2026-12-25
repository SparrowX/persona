package recordingwire

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

func TestClassifyMatchCandidatesBackfillDeterministicOrder(t *testing.T) {
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	end := func(start time.Time) *time.Time {
		e := start.Add(15 * time.Minute)
		return &e
	}
	trimmedAt := base.Add(24 * time.Hour)

	recs := []*Recording{
		{
			ID: "33333333-3333-4333-8333-333333333333", Kind: RecordingMeeting, Complete: true, Chars: 100,
			Revision: 1, MatchedRev: 1, MatchVersion: 0, StartedAt: base, EndedAt: end(base), Duration: 900,
		},
		{
			ID: "22222222-2222-4222-8222-222222222222", Kind: RecordingMeeting, Complete: true, Chars: 100,
			Revision: 1, MatchedRev: 1, MatchVersion: 0, StartedAt: base.Add(time.Hour), EndedAt: end(base.Add(time.Hour)), Duration: 900,
		},
		{
			ID: "11111111-1111-4111-8111-111111111111", Kind: RecordingMeeting, Complete: true, Chars: 100,
			Revision: 1, MatchedRev: 1, MatchVersion: 0, StartedAt: base.Add(time.Hour), EndedAt: end(base.Add(time.Hour)), Duration: 900,
		},
		{
			ID: "44444444-4444-4444-8444-444444444444", Kind: RecordingMeeting, Complete: true, Chars: 100,
			Revision: 1, MatchedRev: 1, MatchVersion: 0, StartedAt: base.Add(2 * time.Hour), EndedAt: end(base.Add(2 * time.Hour)), Duration: 900,
		},
		// Excluded: due (not yet matched), already backfilled, already has meeting, trimmed.
		{
			ID: "55555555-5555-4555-8555-555555555555", Kind: RecordingMeeting, Complete: true, Chars: 100,
			Revision: 2, MatchedRev: 1, MatchVersion: 0, StartedAt: base.Add(3 * time.Hour), EndedAt: end(base.Add(3 * time.Hour)), Duration: 900,
		},
		{
			ID: "66666666-6666-4666-8666-666666666666", Kind: RecordingMeeting, Complete: true, Chars: 100,
			Revision: 1, MatchedRev: 1, MatchVersion: MatchVersionSpanOverlap, StartedAt: base.Add(3 * time.Hour), EndedAt: end(base.Add(3 * time.Hour)), Duration: 900,
		},
		{
			ID: "77777777-7777-4777-8777-777777777777", Kind: RecordingMeeting, Complete: true, Chars: 100,
			Revision: 1, MatchedRev: 1, MatchVersion: 0, Meeting: &MeetingRef{Kind: MeetingRefEvents, ID: "ev-1", Name: "Kept"},
			StartedAt: base.Add(3 * time.Hour), EndedAt: end(base.Add(3 * time.Hour)), Duration: 900,
		},
		{
			ID: "88888888-8888-4888-8888-888888888888", Kind: RecordingMeeting, Complete: true, Chars: 100,
			Revision: 1, MatchedRev: 1, MatchVersion: 0, TrimmedAt: &trimmedAt,
			StartedAt: base.Add(3 * time.Hour), EndedAt: end(base.Add(3 * time.Hour)), Duration: 900,
		},
	}

	due, backfill, _ := ClassifyMatchCandidates(recs, base.Add(48*time.Hour), time.Hour)
	wantDue := []string{"55555555-5555-4555-8555-555555555555"}
	if !slices.Equal(due, wantDue) {
		t.Fatalf("due = %v, want %v", due, wantDue)
	}
	wantBackfill := []string{
		"44444444-4444-4444-8444-444444444444",
		"11111111-1111-4111-8111-111111111111",
		"22222222-2222-4222-8222-222222222222",
		"33333333-3333-4333-8333-333333333333",
	}
	if !slices.Equal(backfill, wantBackfill) {
		t.Fatalf("backfill = %v, want %v", backfill, wantBackfill)
	}
}

func TestBackfillPacerBatchLimitMultiRoundAndSkipNonMatching(t *testing.T) {
	allIDs := []string{"skip-0", "m-1", "skip-1", "m-2", "skip-2", "m-3", "m-4", "skip-3", "m-5"}
	matched := map[string]bool{"m-1": true, "m-2": true, "m-3": true, "m-4": true, "m-5": true}
	done := map[string]bool{}

	var waitCalls []time.Duration
	pacer := BackfillPacer{
		Limit: 3,
		Delay: 25 * time.Millisecond,
		Wait: func(_ context.Context, d time.Duration) error {
			waitCalls = append(waitCalls, d)
			return nil
		},
	}

	runRound := func() []string {
		var round []string
		wrote := pacer.Run(t.Context(), allIDs, func(id string) bool {
			return matched[id] && !done[id]
		}, func(id string) bool {
			if !matched[id] || done[id] {
				return false
			}
			done[id] = true
			round = append(round, id)
			return true
		})
		if wrote != len(round) {
			t.Fatalf("Run returned %d, applied %d", wrote, len(round))
		}
		return round
	}

	// First pass: 3 writes, 2 waits (no wait before first write, no wait for skipped items, no trailing wait).
	r1 := runRound()
	if !slices.Equal(r1, []string{"m-1", "m-2", "m-3"}) {
		t.Fatalf("first pass = %v, want [m-1 m-2 m-3]", r1)
	}
	if len(waitCalls) != 2 {
		t.Fatalf("first pass waits = %d, want 2", len(waitCalls))
	}

	// Second pass: remaining 2 writes, 1 wait.
	waitCalls = nil
	r2 := runRound()
	if !slices.Equal(r2, []string{"m-4", "m-5"}) {
		t.Fatalf("second pass = %v, want [m-4 m-5]", r2)
	}
	if len(waitCalls) != 1 {
		t.Fatalf("second pass waits = %d, want 1", len(waitCalls))
	}

	// Third pass: idempotent no-op, 0 writes and 0 waits.
	waitCalls = nil
	r3 := runRound()
	if len(r3) != 0 || len(waitCalls) != 0 {
		t.Fatalf("third pass wrote=%v waits=%d, want empty/0", r3, len(waitCalls))
	}
}

func TestBackfillPacerCancelStopsPromptly(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	// Pre-canceled context performs zero work.
	preCtx, preCancel := context.WithCancel(t.Context())
	preCancel()
	called := 0
	if got := (BackfillPacer{Limit: 5, Delay: 10 * time.Second}).Run(preCtx, []string{"a", "b"}, nil, func(string) bool {
		called++
		return true
	}); got != 0 || called != 0 {
		t.Fatalf("pre-canceled Run wrote=%d called=%d, want 0/0", got, called)
	}

	// Canceling while waiting in WaitContext exits immediately without running remaining items.
	applied := []string{}
	firstDone := make(chan struct{})
	go func() {
		<-firstDone
		cancel()
	}()
	start := time.Now()
	wrote := (BackfillPacer{Limit: 5, Delay: 10 * time.Second}).Run(ctx, []string{"a", "b", "c"}, nil, func(id string) bool {
		applied = append(applied, id)
		if id == "a" {
			close(firstDone)
		}
		return true
	})
	elapsed := time.Since(start)
	if wrote != 1 || !slices.Equal(applied, []string{"a"}) {
		t.Fatalf("canceled Run wrote=%d applied=%v, want 1 [a]", wrote, applied)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("canceled Run blocked for %v, want prompt exit", elapsed)
	}
	if err := WaitContext(preCtx, time.Second); !errors.Is(err, context.Canceled) {
		t.Fatalf("WaitContext(canceled) = %v, want context.Canceled", err)
	}
}

func TestChangeLinkBackfillKnown(t *testing.T) {
	if !ChangeLinkBackfill.Known() {
		t.Fatal("ChangeLinkBackfill should be known")
	}
	if ChangeLinkBackfill == ChangeMetadata || ChangeLinkBackfill == ChangeSummary || ChangeLinkBackfill == ChangeMessages {
		t.Fatalf("ChangeLinkBackfill=%q must be distinct from existing change kinds", ChangeLinkBackfill)
	}
}
