package supervisequeue

import (
	"testing"
	"time"
)

func TestQueuedReceiptCompletesSupervision(t *testing.T) {
	cases := []struct {
		name        string
		isSupervise bool
		resQueued   bool
		inDoubt     bool
		want        bool
	}{
		{"supervision explicit queued receipt settles", true, true, false, true},
		{"supervision non-queued still confirms transcript", true, false, false, false},
		{"supervision in-doubt does not settle", true, true, true, false},
		{"standalone permission card keeps queued confirmation", false, true, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := QueuedReceiptCompletesSupervision(tc.isSupervise, tc.resQueued, tc.inDoubt); got != tc.want {
				t.Fatalf("QueuedReceiptCompletesSupervision(%v,%v,%v) = %v, want %v",
					tc.isSupervise, tc.resQueued, tc.inDoubt, got, tc.want)
			}
		})
	}
}

func TestPrepareRetryAttemptAndTranscriptCutoff(t *testing.T) {
	t0 := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(10*time.Minute + 30*time.Second)

	var triedAt, doubtedAt time.Time
	if PrepareRetryAttempt(&triedAt, &doubtedAt, t0) {
		t.Fatal("first attempt reported retry")
	}
	if !triedAt.Equal(t0) || !doubtedAt.IsZero() {
		t.Fatalf("after first attempt: triedAt=%v doubtedAt=%v", triedAt, doubtedAt)
	}
	if got := TranscriptCutoffSince(triedAt, doubtedAt); !got.Equal(t0) {
		t.Fatalf("cutoff after first attempt = %v, want %v", got, t0)
	}

	// Retry refreshes TriedAt to t1 (giving a fresh queued-wait clock) while preserving t0 in DoubtedAt for transcript scans.
	if !PrepareRetryAttempt(&triedAt, &doubtedAt, t1) {
		t.Fatal("second attempt did not report retry")
	}
	if !triedAt.Equal(t1) || !doubtedAt.Equal(t0) {
		t.Fatalf("after retry: triedAt=%v doubtedAt=%v, want %v and %v", triedAt, doubtedAt, t1, t0)
	}
	if got := TranscriptCutoffSince(triedAt, doubtedAt); !got.Equal(t0) {
		t.Fatalf("cutoff after retry = %v, want earliest %v", got, t0)
	}
	if since := DeliveryQueuedSince(triedAt, doubtedAt, t0, t0); !since.Equal(t1) {
		t.Fatalf("DeliveryQueuedSince after retry = %v, want fresh %v", since, t1)
	}
	if DeliveryQueuedExpired(DeliveryQueuedSince(triedAt, doubtedAt, t0, t0), t1.Add(time.Minute), 10*time.Minute) {
		t.Fatal("fresh retry attempt expired immediately against stale first-try timestamp")
	}
}

func TestAdvanceRelayLookQueuedWaitAndRelease(t *testing.T) {
	t0 := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	queued := true
	looks := 0
	var lookAfter time.Time

	wait, elapsed, released := AdvanceRelayLook(&queued, &looks, &lookAfter, t0, t0, t0, t0, t0.Add(2*time.Minute), 10*time.Second, 10*time.Minute, 3)
	if released || !queued || looks != 0 || wait != 30*time.Second || elapsed != 0 {
		t.Fatalf("within window: queued=%v looks=%d wait=%v elapsed=%v released=%v", queued, looks, wait, elapsed, released)
	}

	wait, elapsed, released = AdvanceRelayLook(&queued, &looks, &lookAfter, t0, t0, t0, t0, t0.Add(10*time.Minute+5*time.Second), 10*time.Second, 10*time.Minute, 3)
	if !released || queued || looks != 1 || wait != 10*time.Second || elapsed != 10*time.Minute+5*time.Second {
		t.Fatalf("past window: queued=%v looks=%d wait=%v elapsed=%v released=%v", queued, looks, wait, elapsed, released)
	}
}
