package codexhistory

import (
	"testing"
	"time"
)

func TestCarryContextSampleHandlesReplayAndCompaction(t *testing.T) {
	at := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)

	// Quota replay with unchanged total_tokens preserves original sample time & tokens.
	tokens, when, total := CarryContextSample(90000, at, 100000, 90000, at.Add(time.Minute), 100000, false)
	if tokens != 90000 || !when.Equal(at) || total != 100000 {
		t.Fatalf("replay = (%d, %v, %d), want (90000, %v, 100000)", tokens, when, total, at)
	}

	// Newer total_tokens advances sample time and watermark.
	t2 := at.Add(2 * time.Minute)
	tokens, when, total = CarryContextSample(90000, at, 100000, 90000, t2, 200000, false)
	if tokens != 90000 || !when.Equal(t2) || total != 200000 {
		t.Fatalf("new request = (%d, %v, %d), want (90000, %v, 200000)", tokens, when, total, t2)
	}

	// Compaction keeps zeroed tokens/time while retaining the high-water total.
	tokens, when, total = CarryContextSample(90000, t2, 200000, 0, time.Time{}, 0, true)
	if tokens != 0 || !when.IsZero() || total != 200000 {
		t.Fatalf("compacted = (%d, %v, %d), want (0, zero, 200000)", tokens, when, total)
	}

	// Stale quota replay after compaction must not revive compacted context.
	tokens, when, total = CarryContextSample(0, time.Time{}, 200000, 90000, at.Add(4*time.Minute), 200000, false)
	if tokens != 0 || !when.IsZero() || total != 200000 {
		t.Fatalf("post-compaction replay = (%d, %v, %d), want (0, zero, 200000)", tokens, when, total)
	}

	// Fresh request after compaction advances cleanly.
	t5 := at.Add(5 * time.Minute)
	tokens, when, total = CarryContextSample(0, time.Time{}, 200000, 80000, t5, 300000, false)
	if tokens != 80000 || !when.Equal(t5) || total != 300000 {
		t.Fatalf("post-compaction fresh = (%d, %v, %d), want (80000, %v, 300000)", tokens, when, total, t5)
	}
}
