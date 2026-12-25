package pushburst_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/hub/pushburst"
)

func TestInWindow(t *testing.T) {
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Skip("no tzdata:", err)
	}
	at := func(hh, mm int) time.Time { return time.Date(2026, 11, 6, hh, mm, 0, 0, time.UTC) }
	for _, tc := range []struct {
		name           string
		start, end, tz string
		t              time.Time
		loc            *time.Location
		want           bool
	}{
		{"same day inside", "13:00", "15:00", "", at(14, 0), time.UTC, true},
		{"same day end is outside", "13:00", "15:00", "", at(15, 0), time.UTC, false},
		{"start is inside", "13:00", "15:00", "", at(13, 0), time.UTC, true},
		{"across midnight, late", "23:00", "07:00", "", at(23, 30), time.UTC, true},
		{"across midnight, early", "23:00", "07:00", "", at(6, 59), time.UTC, true},
		{"across midnight, day", "23:00", "07:00", "", at(12, 0), time.UTC, false},
		{"start equals end is no window", "07:00", "07:00", "", at(7, 0), time.UTC, false},
		// 15:00 UTC is 00:00 in Tokyo.
		{"the fallback zone", "23:00", "07:00", "", at(15, 0), tokyo, true},
		{"its own zone over the fallback", "23:00", "07:00", "UTC", at(15, 0), tokyo, false},
		// No zone at all reads UTC, whatever the machine's zone is (#5878).
		{"no zone at all, inside in UTC", "13:00", "15:00", "", at(14, 0), nil, true},
		{"no zone at all, outside in UTC", "13:00", "15:00", "", at(16, 0), nil, false},
		{"bad times", "25:00", "07:00", "", at(1, 0), time.UTC, false},
	} {
		if got := pushburst.InWindow(tc.t, tc.start, tc.end, tc.tz, tc.loc); got != tc.want {
			t.Errorf("%s: InWindow = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestValidWindow(t *testing.T) {
	for _, tc := range []struct {
		start, end, tz string
		want           bool
	}{
		{"23:00", "07:00", "", true},
		{"00:00", "23:59", "UTC", true},
		{"", "07:00", "", false},
		{"", "", "", false},
		{"7:00", "08:00", "", false},
		{"24:00", "08:00", "", false},
		{"23:60", "08:00", "", false},
		{"23:00", "08:00", "Not/AZone", false},
	} {
		if got := pushburst.ValidWindow(tc.start, tc.end, tc.tz); got != tc.want {
			t.Errorf("%q to %q in %q: %v, want %v", tc.start, tc.end, tc.tz, got, tc.want)
		}
	}
}
