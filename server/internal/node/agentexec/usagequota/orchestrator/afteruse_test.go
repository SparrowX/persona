package orchestrator

import (
	"slices"
	"testing"
	"time"
)

func TestAfterUseQueueDedupeOrderingAndOffSwitch(t *testing.T) {
	start := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	q := NewAfterUseQueue()
	if !q.QueueUse("agy@work", start) {
		t.Fatal("first QueueUse must queue")
	}
	if q.QueueUse("agy@work", start.Add(AgyAfterUseDelay/2)) {
		t.Fatal("duplicate QueueUse must share the first read")
	}
	if !q.QueueUse("agy@home", start) {
		t.Fatal("distinct launcher must queue")
	}
	if got := q.QueuedCount(); got != 2 {
		t.Fatalf("QueuedCount = %d, want 2", got)
	}
	if launcher, wait, ok := q.TakeDue(start); launcher != "" || wait != AgyAfterUseDelay || !ok {
		t.Fatalf("before delay: %q %v %t", launcher, wait, ok)
	}
	var taken []string
	for {
		launcher, _, ok := q.TakeDue(start.Add(AgyAfterUseDelay))
		if !ok {
			break
		}
		taken = append(taken, launcher)
	}
	if !slices.Equal(taken, []string{"agy@home", "agy@work"}) {
		t.Fatalf("taken = %v, want [agy@home agy@work]", taken)
	}
	q.SetOff(true)
	if q.QueueUse("agy@work", start) || q.QueuedCount() != 0 {
		t.Fatal("queued while off")
	}
}

func TestAfterUseDueBoundaries(t *testing.T) {
	start := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	if !AfterUseDue(time.Time{}, false, start) {
		t.Fatal("never-read account must be due")
	}
	nextOK := start.Add(AgyMinInterval)
	if AfterUseDue(nextOK, false, start.Add(AgyAfterUseGap-time.Nanosecond)) {
		t.Fatal("before AgyAfterUseGap must not be due")
	}
	if !AfterUseDue(nextOK, false, start.Add(AgyAfterUseGap)) {
		t.Fatal("at exact AgyAfterUseGap must be due")
	}
	nextErr := start.Add(AgyErrorBackoff)
	if AfterUseDue(nextErr, true, start.Add(AgyErrorBackoff-time.Nanosecond)) {
		t.Fatal("before AgyErrorBackoff must not be due")
	}
	if !AfterUseDue(nextErr, true, start.Add(AgyErrorBackoff)) {
		t.Fatal("at exact AgyErrorBackoff must be due")
	}
}
