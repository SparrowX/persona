package taskapp

import (
	"testing"
	"time"
)

// pending_since is set on the way into pending_review, kept by every write while the review waits, and gone in every
// other state. A review that waited before the hub kept the time gets none from a later write.
func TestPendingSinceFollowsTheReviewState(t *testing.T) {
	t0 := time.Date(2026, 11, 15, 8, 0, 0, 0, time.UTC)
	t1 := t0.Add(20 * time.Minute)
	for _, c := range []struct {
		name          string
		before, after string
		since         *time.Time
		want          *time.Time
	}{
		{"judged finished", "", "pending_review", nil, &t1},
		{"finished after a rework", "rework", "pending_review", nil, &t1},
		{"finished again after it was accepted and reopened", "accepted", "pending_review", nil, &t1},
		{"another write while the review waits", "pending_review", "pending_review", &t0, &t0},
		{"a review that waited with no time recorded", "pending_review", "pending_review", nil, nil},
		{"accepted", "pending_review", "accepted", &t0, nil},
		{"sent back", "pending_review", "rework", &t0, nil},
		{"for the owner", "pending_review", "needs_user", &t0, nil},
		{"its agent works again", "pending_review", "", &t0, nil},
		{"never waited", "", "", nil, nil},
	} {
		got := PendingSince(c.before, c.after, c.since, t1)
		if (got == nil) != (c.want == nil) || got != nil && !got.Equal(*c.want) {
			t.Errorf("%s: pending_since = %v, want %v", c.name, got, c.want)
		}
	}
}
