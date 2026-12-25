package codexhome

import (
	"fmt"
	"testing"
	"time"
)

// A rollout refresh that just began must keep serving the previous snapshot when the
// index's ~1s reuse window lapsed a moment ago, so a routine refresh is not reported as
// an unavailable home (which would resend the whole session table).
func TestClassifySnapshotFailureToleratesRecentlyLapsedFreshWindow(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	const grace = DefaultGrace
	facts := func(refreshAge time.Duration, scanOK, absent bool, freshUntil time.Time, probe bool) SnapshotFacts {
		return NewSnapshotFacts(now, now.Add(-refreshAge), grace, DefaultScanWait,
			true, scanOK, absent, freshUntil, probe, false, time.Time{}, false)
	}
	cases := []struct {
		name  string
		facts SnapshotFacts
		want  string
	}{
		{"window lapsed one second ago", facts(0, true, false, now.Add(-time.Second), false), ""},
		{"window lapsed one grace ago", facts(time.Second, true, false, now.Add(-grace), false), ""},
		{"verification just inside the stale bound", facts(0, true, false, now.Add(-VerifyStaleGraces*grace+time.Millisecond), false), ""},
		{"verification at the stale bound", facts(0, true, false, now.Add(-VerifyStaleGraces*grace), false), ReasonSnapshotExpired},
		{"verification far too old", facts(0, true, false, now.Add(-time.Hour), false), ReasonSnapshotExpired},
		{"explicitly invalidated verification", facts(0, true, false, time.Time{}, false), ReasonSnapshotExpired},
		{"refresh stalled past grace", facts(grace, true, false, now.Add(-time.Second), false), ReasonRefreshPastGrace},
		{"last scan failed", facts(0, false, false, time.Time{}, false), ReasonSnapshotFailed},
		{"home confirmed absent", facts(0, true, true, now.Add(-time.Second), false), ReasonSnapshotAbsent},
		{"probe running", facts(0, true, false, now.Add(-time.Second), true), ReasonProbeRunning},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClassifySnapshotFailure(tc.facts); got != tc.want {
				t.Fatalf("reason = %q, want %q", got, tc.want)
			}
		})
	}
}

// No scan at all and a refresh with no earlier verified scan stay unavailable.
func TestClassifySnapshotFailureNeedsAVerifiedScan(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	f := NewSnapshotFacts(now, now, DefaultGrace, DefaultScanWait,
		false, false, false, time.Time{}, false, false, time.Time{}, false)
	if got := ClassifySnapshotFailure(f); got != ReasonNoIndexSnapshot {
		t.Fatalf("reason = %q, want %q", got, ReasonNoIndexSnapshot)
	}
}

// Migrated from node/codex_rollout_refresh_test.go (Refs #41307, W13-5D).
// Verifies every ineligible home state rejects busy-cache snapshot reuse.
func TestCodexRolloutCacheContentionRequiresHealthySnapshot(t *testing.T) {
	for _, tc := range []struct {
		name               string
		hasSnapshot        bool
		scanOK, scanAbsent bool
		hasProbe, hasRun   bool
		runAge             time.Duration
	}{
		{name: "first_scan", hasSnapshot: true, hasRun: true},
		{name: "no_completed_snapshot", hasSnapshot: false, scanOK: true},
		{name: "failed", hasSnapshot: true},
		{name: "absent", hasSnapshot: true, scanOK: true, scanAbsent: true},
		{name: "probe", hasSnapshot: true, scanOK: true, hasProbe: true},
		{name: "scan_past_grace", hasSnapshot: true, scanOK: true, hasRun: true, runAge: DefaultGrace},
	} {
		t.Run(tc.name, func(t *testing.T) {
			verified := VerifiedHome(tc.scanOK, tc.scanAbsent, tc.hasProbe)
			reusable := tc.hasSnapshot && CanUseSnapshotForBusyCache(verified, 0, tc.runAge, DefaultGrace, tc.hasRun)
			if reusable {
				t.Fatalf("busy cache reused an ineligible snapshot for %s", tc.name)
			}
		})
	}
}

// Migrated from node/codex_rollout_refresh_test.go (Refs #41307, W13-5D).
// Verifies every unhealthy home-index state rejects refresh snapshot fallback and
// formats the exact unavailable diagnostic line.
func TestCodexRolloutSnapshotRequiresHealthyHomeIndex(t *testing.T) {
	for _, tc := range []struct {
		name, reason               string
		rows, scan, probe, refresh int
	}{
		{name: "no rollout snapshot", reason: ReasonNoRolloutSnapshot},
		{name: "unverified", reason: ReasonNoIndexSnapshot, rows: 3},
		{name: "failed", reason: ReasonSnapshotFailed, rows: 3},
		{name: "absent", reason: ReasonSnapshotAbsent, rows: 3},
		{name: "expired", reason: ReasonSnapshotExpired, rows: 3},
		{name: "stalled scan", reason: ReasonStall, rows: 3, scan: 100},
		{name: "probe in progress", reason: ReasonProbeRunning, rows: 3, probe: 20},
		{name: "stalled rollout refresh", reason: ReasonRefreshPastGrace, rows: 3, refresh: 15000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const home = "/tmp/codex-home"
			now := time.Unix(1_700_000_000, 0)
			hasPrevious := true
			hasScan, scanOK, scanAbsent := true, true, false
			freshUntil := now.Add(time.Second)
			var scanStarted, probeStarted time.Time
			hasProbe, hasRun := false, false
			refreshStarted := now

			switch tc.name {
			case "no rollout snapshot":
				hasPrevious = false
			case "unverified":
				hasScan = false
			case "failed":
				scanOK, freshUntil, hasRun, scanStarted = false, time.Time{}, true, now
			case "absent":
				scanAbsent = true
			case "expired":
				freshUntil = now.Add(-5 * time.Minute)
			case "stalled scan":
				freshUntil, hasRun, scanStarted = time.Time{}, true, now.Add(-DefaultScanWait)
			case "probe in progress":
				hasProbe, probeStarted = true, now.Add(-20*time.Millisecond)
			case "stalled rollout refresh":
				refreshStarted = now.Add(-DefaultGrace)
			}

			facts := NewSnapshotFacts(
				now, refreshStarted, DefaultGrace, DefaultScanWait,
				hasScan, scanOK, scanAbsent, freshUntil,
				hasProbe, hasRun, scanStarted, false,
			)
			reason := EvaluateRefreshSnapshot(hasPrevious, facts)
			if reason != tc.reason {
				t.Fatalf("reason = %q, want %q", reason, tc.reason)
			}
			var gate UnavailableLogGate
			allowed, suppressed := gate.Allow(now, time.Minute)
			if !allowed || suppressed != 0 {
				t.Fatalf("first gate Allow = (%t, %d), want (true, 0)", allowed, suppressed)
			}
			got := UnavailableLogLine(NewUnavailableLogInfo(
				home, reason, "test-refresh-holder", 0, tc.rows, suppressed, now,
				scanStarted, probeStarted, refreshStarted,
			))
			want := fmt.Sprintf("codex home unavailable home=%q reason=%s snapshot_rows=%d scan_ms=%d probe_ms=%d refresh_ms=%d suppressed=0 holder=test-refresh-holder held_ms=0",
				home, tc.reason, tc.rows, tc.scan, tc.probe, tc.refresh)
			if got != want {
				t.Fatalf("log = %q, want %q", got, want)
			}
			// A second emission within the minute window is suppressed and counted.
			if ok, _ := gate.Allow(now.Add(10*time.Second), time.Minute); ok {
				t.Fatal("gate allowed duplicate log inside throttle window")
			}
			if ok, sup := gate.Allow(now.Add(time.Minute), time.Minute); !ok || sup != 1 {
				t.Fatalf("post-window Allow = (%t, %d), want (true, 1)", ok, sup)
			}
		})
	}
}
