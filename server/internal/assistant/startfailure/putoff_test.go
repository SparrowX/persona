package startfailure

import (
	"testing"
	"time"
)

// A to-do put off to Someday never waits for its start (#39660): reconnect sweeps clear its queue and a replay
// does not dispatch it. Every other guard of TodoWaitsForStart keeps its meaning.
func TestTodoWaitsForStartPutOff(t *testing.T) {
	now := time.Now().UTC()
	since := now.Add(-time.Minute)
	reopenedBefore, reopenedAfter := now.Add(-2*time.Minute), now.Add(time.Minute)
	for _, tc := range []struct {
		name                            string
		origin, startError              string
		done, cancelled, putOff, active bool
		reopenedAt                      *time.Time
		at                              time.Time
		want                            bool
	}{
		{"open unstarted", "conv1", "", false, false, false, false, nil, since, true},
		{"put off", "conv1", "", false, false, true, false, nil, since, false},
		{"done", "conv1", "", true, false, false, false, nil, since, false},
		{"cancelled", "conv1", "", false, true, false, false, nil, since, false},
		{"failed start", "conv1", "boom", false, false, false, false, nil, since, false},
		{"active agent", "conv1", "", false, false, false, true, nil, since, false},
		{"no origin", "", "", false, false, false, false, nil, since, false},
		{"zero since", "conv1", "", false, false, false, false, nil, time.Time{}, false},
		{"reopened before", "conv1", "", false, false, false, false, &reopenedBefore, since, true},
		{"reopened after", "conv1", "", false, false, false, false, &reopenedAfter, since, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := TodoWaitsForStart(tc.origin, tc.startError, tc.done, tc.cancelled, tc.putOff, tc.active, tc.reopenedAt, tc.at)
			if got != tc.want {
				t.Fatalf("TodoWaitsForStart = %v, want %v", got, tc.want)
			}
		})
	}
}

// A put-off queued start is always cleared by the reconnect sweep: ReconnectSweepAction with waits=false clears
// regardless of expiry or reachability.
func TestReconnectSweepClearsPutOff(t *testing.T) {
	now := time.Now().UTC()
	if got := ReconnectSweepAction(false, false, false, func() bool { return true }); got != "clear" {
		t.Fatalf("unclaimed put-off reconnect sweep = %q, want clear", got)
	}
	if got := ReconnectSweepAction(false, TodoWaitsForStart("conv1", "", false, false, true, false, nil, now), false, func() bool { return true }); got != "clear" {
		t.Fatalf("claimed-less put-off to-do sweep = %q, want clear", got)
	}
	if got := ReconnectSweepAction(true, false, false, func() bool { return true }); got != "" {
		t.Fatalf("in-flight claim must be left alone = %q", got)
	}
}
