package codexhome

import (
	"strings"
	"testing"
	"time"
)

func TestUnavailableLogLineFormat(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	got := UnavailableLogLine(NewUnavailableLogInfo(
		"/tmp/codex", ReasonProbeRunning, "", 0, 12, 3, now,
		now.Add(-5*time.Second), now.Add(-61*time.Second), now.Add(-2*time.Second),
	))
	want := "codex home unavailable home=\"/tmp/codex\" reason=probe_running snapshot_rows=12 " +
		"scan_ms=5000 probe_ms=61000 refresh_ms=2000 suppressed=3 holder=- held_ms=0"
	if got != want {
		t.Fatalf("line = %q\nwant %q", got, want)
	}
}

func TestUnavailableLogLineDefaultsAndHolder(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	got := UnavailableLogLine(NewUnavailableLogInfo(
		"h", ReasonError, "worker-1", 7*time.Millisecond, 0, 0, now, time.Time{}, time.Time{}, time.Time{},
	))
	if !strings.Contains(got, "holder=worker-1") || !strings.Contains(got, "held_ms=7") {
		t.Fatalf("holder/held not rendered: %q", got)
	}
	if strings.Contains(got, "scan_ms=-") || strings.Contains(got, "probe_ms=-") || strings.Contains(got, "refresh_ms=-") {
		t.Fatalf("zero starts must clamp to 0ms: %q", got)
	}
}
