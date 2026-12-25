package runtimeextras

import (
	"testing"
	"time"
)

// A runtime's card waits up to the host's cap, or ReadCardWait (24 h) when it is to read; seconds from the runtime only
// shorten its life.
func TestCardWait(t *testing.T) {
	const hook = 30 * time.Minute
	for _, tc := range []struct {
		name         string
		seconds      int
		terminalOnly bool
		want         time.Duration
	}{
		{"default", 0, false, hook},
		{"negative", -10, false, hook},
		{"shorter", 60, false, time.Minute},
		{"never longer", 7200, false, hook},
		{"to read", 0, true, ReadCardWait},
		{"to read, shorter", 7200, true, 2 * time.Hour},
		{"to read, never longer", 48 * 3600, true, ReadCardWait},
	} {
		if got := CardWait(tc.seconds, hook, tc.terminalOnly); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}
