package outboundreceipt

import (
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestActionLedgerPreSkipIDRingBoundsAdoptionAndWarnings(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	ledger := NewActionLedger(
		WithLedgerCapacity(3),
		WithLedgerClock(func() time.Time { return now }),
	)

	// Pre-skip action_id format ("obe_" + 32 lowercase hex chars).
	id1 := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
	if !strings.HasPrefix(id1, ActionIDPrefix) || len(id1) != len(ActionIDPrefix)+32 {
		t.Fatalf("unexpected action_id format: %q", id1)
	}

	candHash := HashPayload("Composed first draft for peer.")
	// Generator recording model call NEVER self-reports ComposedAdopted=true.
	ledger.RecordModelCall(id1, NewModelCallRecord(
		true, "direct-model", 100, 40, 210, CallOK, candHash, AirlockPassed,
		"Keep literal term: ABC-7\x00", strings.Repeat("w", 250),
	))
	rec, ok := ledger.Get(id1)
	if !ok {
		t.Fatal("receipt missing after RecordModelCall")
	}
	if rec.ComposedAdopted() {
		t.Fatal("ComposedAdopted must stay false until card publisher stamps RenderedCardHash")
	}
	if ws := rec.PreSendWarnings(); len(ws) != 2 || strings.ContainsRune(ws[0], 0) || len([]rune(ws[1])) > maxReceiptWarningRunes {
		t.Fatalf("PreSendWarnings not sanitized/bounded: %#v", ws)
	}

	// Card publisher stamps matching hash -> ComposedAdopted becomes true.
	ledger.RecordRenderedCard(id1, candHash)
	ledger.RecordUserResolution(id1, ResolutionAllowedIdentitySwitched, "approved-hash-1")
	ledger.RecordPlatformOutcome(id1, PlatformSent, "approved-hash-1", "approved-hash-1")

	rec, _ = ledger.Get(id1)
	if !rec.ComposedAdopted() || rec.RenderedCardHash() != candHash || rec.UserResolution() != ResolutionAllowedIdentitySwitched || rec.PlatformOutcome() != PlatformSent {
		t.Fatalf("unexpected settled receipt: adopted=%v render=%q res=%s plat=%s",
			rec.ComposedAdopted(), rec.RenderedCardHash(), rec.UserResolution(), rec.PlatformOutcome())
	}
	rawSnap, err := rec.SnapshotJSON()
	if err != nil {
		t.Fatalf("SnapshotJSON error: %v", err)
	}
	var snap map[string]any
	if err := json.Unmarshal(rawSnap, &snap); err != nil {
		t.Fatalf("SnapshotJSON invalid JSON: %v", err)
	}
	if snap["action_id"] != id1 || snap["composed_adopted"] != true || snap["user_resolution"] != "allowed_identity_switched" {
		t.Fatalf("unexpected SnapshotJSON fields: %s", string(rawSnap))
	}

	// Mismatched RenderedCardHash (baseline shown instead of candidate) -> ComposedAdopted stays false.
	id2 := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
	ledger.RecordModelCall(id2, NewModelCallRecord(true, "direct-model", 50, 20, 120, CallOK, HashPayload("candidate A"), AirlockPassed))
	ledger.RecordRenderedCard(id2, HashPayload("baseline B"))
	rec2, _ := ledger.Get(id2)
	if rec2.ComposedAdopted() {
		t.Fatal("mismatched RenderedCardHash must NOT set ComposedAdopted=true")
	}

	// Uncovered bypass path recorded honestly in CoverageSnapshot.
	id3 := ledger.RecordUncoveredBypass("", "larkcli", "main", AudienceExternalHuman, "h3", "h3")
	// 4th entry evicts id1 from capacity-3 ring cleanly.
	id4 := ledger.BeginAction("", "larkcli", "main", AudienceSelf, false, EligibilitySkippedSelfChat)
	if _, found := ledger.Get(id1); found {
		t.Fatalf("ring capacity=3 should have evicted oldest entry %s", id1)
	}
	for _, keep := range []string{id2, id3, id4} {
		if _, found := ledger.Get(keep); !found {
			t.Fatalf("expected %s to remain in ring", keep)
		}
	}
	cov := ledger.CoverageSnapshot()
	if cov.TotalEligibleExternal() != 2 || cov.CoveredCount() != 1 || cov.UncoveredBypassCount() != 1 || cov.PaidModelCalls() != 1 || cov.PaidZeroRenderCount() != 1 {
		t.Fatalf("unexpected CoverageSnapshot: %+v", cov)
	}
}

func TestActionLedgerPaidGenZeroRenderCircuitBreakerLifecycle(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	var logs []string
	ledger := NewActionLedger(
		WithLedgerClock(func() time.Time { return now }),
		WithBreakerThreshold(5),
		WithBreakerWindow(15*time.Minute),
		WithBreakerCooldown(10*time.Minute),
		WithBreakerLogf(func(format string, args ...any) { logs = append(logs, format) }),
	)

	// 4 paid calls with zero render keep breaker closed.
	for i := range 4 {
		id := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
		if !ledger.AllowPaidGeneration(id, now) {
			t.Fatalf("call %d unexpectedly blocked before threshold", i+1)
		}
		ledger.RecordModelCall(id, NewModelCallRecord(true, "m", 10, 5, 100, CallTimeout, "", AirlockDegradedPlain))
		now = now.Add(30 * time.Second)
	}
	if ledger.CoverageSnapshot().BreakerState() != BreakerClosed {
		t.Fatalf("breaker tripped early: %s", ledger.CoverageSnapshot().BreakerState())
	}

	// 5th paid-gen-zero-render trips breaker OPEN and logs a single warning.
	id5 := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
	if !ledger.AllowPaidGeneration(id5, now) {
		t.Fatal("5th call should still be allowed before tripping")
	}
	ledger.RecordModelCall(id5, NewModelCallRecord(true, "m", 10, 5, 100, CallOK, HashPayload("bad"), AirlockRejectedFabricatedURL))
	if ledger.CoverageSnapshot().BreakerState() != BreakerOpen {
		t.Fatalf("expected BreakerOpen after 5 failures, got %s", ledger.CoverageSnapshot().BreakerState())
	}
	if len(logs) != 1 {
		t.Fatalf("expected 1 warning log when opening breaker, got %d", len(logs))
	}

	// During cooldown, AllowPaidGeneration returns false (0 tokens burned).
	now = now.Add(5 * time.Minute)
	if ledger.AllowPaidGeneration("obe_during_cooldown", now) {
		t.Fatal("breaker OPEN must block paid generation during cooldown")
	}

	// After cooldown elapses, strictly 1 half-open probe is admitted; concurrent 2nd call is blocked.
	now = now.Add(6 * time.Minute)
	probeFail := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
	if !ledger.AllowPaidGeneration(probeFail, now) {
		t.Fatal("expected single half-open probe after cooldown")
	}
	if ledger.CoverageSnapshot().BreakerState() != BreakerHalfOpen {
		t.Fatalf("expected BreakerHalfOpen, got %s", ledger.CoverageSnapshot().BreakerState())
	}
	if ledger.AllowPaidGeneration("obe_concurrent_second", now) {
		t.Fatal("second concurrent call while half-open probe is in flight must be blocked")
	}

	// Probe fails (aborted before render) -> breaker re-opens for another cooldown.
	ledger.RecordModelCall(probeFail, NewModelCallRecord(true, "m", 10, 5, 100, CallOK, HashPayload("probe-1"), AirlockPassed))
	ledger.RecordRenderAborted(probeFail)
	if ledger.CoverageSnapshot().BreakerState() != BreakerOpen {
		t.Fatalf("failed half-open probe must re-open breaker, got %s", ledger.CoverageSnapshot().BreakerState())
	}
	if ledger.AllowPaidGeneration("obe_reopen_cooldown", now.Add(2*time.Minute)) {
		t.Fatal("re-opened breaker must stay closed to paid generation during new cooldown")
	}

	// Advance past second cooldown; probe succeeds with matching RenderedCardHash -> closes breaker!
	now = now.Add(11 * time.Minute)
	probeOK := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
	if !ledger.AllowPaidGeneration(probeOK, now) {
		t.Fatal("expected half-open probe after second cooldown")
	}
	hOK := HashPayload("Clean composed probe text.")
	ledger.RecordModelCall(probeOK, NewModelCallRecord(true, "m", 10, 5, 100, CallOK, hOK, AirlockPassed))
	ledger.RecordRenderedCard(probeOK, hOK)
	if ledger.CoverageSnapshot().BreakerState() != BreakerClosed {
		t.Fatalf("successful half-open probe must close breaker, got %s", ledger.CoverageSnapshot().BreakerState())
	}
	if !ledger.AllowPaidGeneration("obe_after_close", now) {
		t.Fatal("closed breaker must allow subsequent paid generation")
	}
}

func TestActionLedgerBreakerHardeningProbeTTLWindowEvictionLockAndResolutions(t *testing.T) {
	now := time.Date(2026, 12, 23, 13, 0, 0, 0, time.UTC)
	var ledger *ActionLedger
	logCalls := 0
	ledger = NewActionLedger(
		WithLedgerCapacity(2),
		WithLedgerClock(func() time.Time { return now }),
		WithBreakerThreshold(5),
		WithBreakerWindow(15*time.Minute),
		WithBreakerCooldown(10*time.Minute),
		WithBreakerProbeTTL(45*time.Second),
		WithBreakerLogf(func(string, ...any) {
			// Proves logf is invoked strictly AFTER l.mu.Unlock (re-entering CoverageSnapshot must not deadlock).
			_ = ledger.CoverageSnapshot()
			logCalls++
		}),
	)

	// 1. Sliding window in BreakerClosed: 4 fails + 1 win + 1 fail MUST still trip OPEN!
	stalePending := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
	ledger.RecordModelCall(stalePending, NewModelCallRecord(true, "m", 10, 5, 50, CallOK, HashPayload("stale"), AirlockPassed))
	for i := range 4 {
		id := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
		if !ledger.AllowPaidGeneration(id, now) {
			t.Fatalf("fail %d unexpectedly blocked", i+1)
		}
		ledger.RecordModelCall(id, NewModelCallRecord(true, "m", 10, 5, 50, CallTimeout, "", AirlockDegradedPlain))
		now = now.Add(10 * time.Second)
	}
	winID := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
	winH := HashPayload("good")
	ledger.RecordModelCall(winID, NewModelCallRecord(true, "m", 10, 5, 50, CallOK, winH, AirlockPassed))
	ledger.RecordRenderedCard(winID, winH)
	if ledger.CoverageSnapshot().BreakerState() != BreakerClosed {
		t.Fatalf("expected closed after 4 fails + 1 win, got %s", ledger.CoverageSnapshot().BreakerState())
	}
	// 5th fail in window trips OPEN (single win did NOT clear zeroRenderTimes).
	tripID := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
	ledger.RecordModelCall(tripID, NewModelCallRecord(true, "m", 10, 5, 50, CallTimeout, "", AirlockDegradedPlain))
	if ledger.CoverageSnapshot().BreakerState() != BreakerOpen || logCalls != 1 {
		t.Fatalf("expected BreakerOpen + 1 log after 5th fail in window, got state=%s logs=%d", ledger.CoverageSnapshot().BreakerState(), logCalls)
	}

	// 2. Stale completion arriving during BreakerOpen must NOT extend openUntil.
	ledger.RecordRenderAborted(stalePending)
	now = now.Add(10*time.Minute + time.Second)

	// 3. Half-open probe bound to probeID: unrelated stale completion cannot transition breaker; ReleaseProbe(false) frees slot cleanly.
	probeWithdrawn := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
	if !ledger.AllowPaidGeneration(probeWithdrawn, now) {
		t.Fatal("expected half-open probe after cooldown")
	}
	unrelated := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
	hUnrel := HashPayload("unrelated")
	ledger.RecordModelCall(unrelated, NewModelCallRecord(true, "m", 10, 5, 50, CallOK, hUnrel, AirlockPassed))
	ledger.RecordRenderedCard(unrelated, hUnrel)
	if ledger.CoverageSnapshot().BreakerState() != BreakerHalfOpen {
		t.Fatalf("unrelated completion must NOT close HalfOpen breaker, got %s", ledger.CoverageSnapshot().BreakerState())
	}
	ledger.ReleaseProbe(probeWithdrawn, false)
	if ledger.CoverageSnapshot().BreakerState() != BreakerHalfOpen {
		t.Fatalf("user withdrawal ReleaseProbe(false) must keep breaker HalfOpen for next probe, got %s", ledger.CoverageSnapshot().BreakerState())
	}

	// 4. Hung half-open probe exceeding probeTTL re-opens breaker cleanly (zero permanent deadlock).
	probeHung := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
	if !ledger.AllowPaidGeneration(probeHung, now) {
		t.Fatal("expected half-open slot after ReleaseProbe(false)")
	}
	now = now.Add(46 * time.Second)
	if ledger.AllowPaidGeneration("obe_after_ttl", now) {
		t.Fatal("expired half-open probe must re-open breaker and reject caller")
	}
	if ledger.CoverageSnapshot().BreakerState() != BreakerOpen {
		t.Fatalf("expected BreakerOpen after hung probe TTL expiry, got %s", ledger.CoverageSnapshot().BreakerState())
	}

	// 5. Ring eviction during active half-open probe still settles cleanly via RecordRenderAborted.
	now = now.Add(11 * time.Minute)
	probeEvicted := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
	if !ledger.AllowPaidGeneration(probeEvicted, now) {
		t.Fatal("expected half-open probe after TTL re-open cooldown")
	}
	// Capacity is 2: adding 2 more entries evicts probeEvicted from ring.
	_ = ledger.BeginAction("", "larkcli", "main", AudienceSelf, false, EligibilitySkippedSelfChat)
	_ = ledger.BeginAction("", "larkcli", "main", AudienceSelf, false, EligibilitySkippedSelfChat)
	if _, found := ledger.Get(probeEvicted); found {
		t.Fatal("expected probeEvicted to be evicted from capacity-2 ring")
	}
	ledger.RecordRenderAborted(probeEvicted)
	if ledger.CoverageSnapshot().BreakerState() != BreakerOpen {
		t.Fatalf("evicted half-open probe must still settle and re-open breaker, got %s", ledger.CoverageSnapshot().BreakerState())
	}

	// 6. RecordUserResolution never downgrades settled allowed_* resolutions.
	resID := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
	ledger.RecordUserResolution(resID, ResolutionAllowedUnedited, "h1")
	ledger.RecordUserResolution(resID, ResolutionWithdrawn, "")
	ledger.RecordUserResolution(resID, ResolutionDeclined, "")
	ledger.RecordUserResolution(resID, ResolutionExpired, "")
	ledger.RecordUserResolution(resID, ResolutionPending, "")
	rec, _ := ledger.Get(resID)
	if rec.UserResolution() != ResolutionAllowedUnedited {
		t.Fatalf("allowed resolution must never be downgraded, got %s", rec.UserResolution())
	}
}

// Regression for #39689 P2: after ReleaseProbe(id, false) frees the HalfOpen probe slot (e.g.
// owner withdrawal), unrelated stale in-flight completions (adopted=true or adopted=false) must
// NOT close or re-open the breaker, and a subsequent probe must succeed and transition cleanly.
func TestActionLedgerHalfOpenUnboundProbeIgnoresStaleCompletionsAndCoverageRatio(t *testing.T) {
	tripAndReleaseHalfOpen := func(t *testing.T, clock *time.Time) *ActionLedger {
		t.Helper()
		ledger := NewActionLedger(
			WithLedgerClock(func() time.Time { return *clock }),
			WithBreakerThreshold(5),
			WithBreakerWindow(15*time.Minute),
			WithBreakerCooldown(10*time.Minute),
		)
		return ledger
	}

	t.Run("stale_adopted_true_cannot_close_unbound_half_open", func(t *testing.T) {
		now := time.Date(2026, 12, 23, 14, 0, 0, 0, time.UTC)
		ledger := tripAndReleaseHalfOpen(t, &now)

		// Unrelated in-flight call starts BEFORE breaker opens.
		staleID := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
		staleHash := HashPayload("stale composed candidate")
		ledger.RecordModelCall(staleID, NewModelCallRecord(true, "m", 20, 10, 80, CallOK, staleHash, AirlockPassed))

		// Trip breaker OPEN with 5 zero-render failures.
		for range 5 {
			id := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
			if !ledger.AllowPaidGeneration(id, now) {
				t.Fatal("expected closed breaker to allow failure before threshold")
			}
			ledger.RecordModelCall(id, NewModelCallRecord(true, "m", 10, 5, 50, CallTimeout, "", AirlockDegradedPlain))
			now = now.Add(10 * time.Second)
		}
		if ledger.CoverageSnapshot().BreakerState() != BreakerOpen {
			t.Fatalf("expected BreakerOpen, got %s", ledger.CoverageSnapshot().BreakerState())
		}

		// Advance past cooldown -> bind probe -> owner withdraws via ReleaseProbe(probeID, false).
		now = now.Add(11 * time.Minute)
		probeID := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
		if !ledger.AllowPaidGeneration(probeID, now) {
			t.Fatal("expected half-open probe admission")
		}
		ledger.ReleaseProbe(probeID, false)
		if ledger.CoverageSnapshot().BreakerState() != BreakerHalfOpen {
			t.Fatalf("expected BreakerHalfOpen after ReleaseProbe(false), got %s", ledger.CoverageSnapshot().BreakerState())
		}

		// Stale in-flight completion arrives with adopted=true while no probe is bound:
		// MUST NOT close the breaker!
		ledger.RecordRenderedCard(staleID, staleHash)
		if got := ledger.CoverageSnapshot().BreakerState(); got != BreakerHalfOpen {
			t.Fatalf("stale adopted=true completion closed unbound HalfOpen breaker: got %s, want half_open", got)
		}

		// Next probe MUST be admitted and cleanly close the breaker on matching render.
		nextProbeID := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
		if !ledger.AllowPaidGeneration(nextProbeID, now) {
			t.Fatal("next half-open probe must be admitted")
		}
		nextHash := HashPayload("fresh probe candidate")
		ledger.RecordModelCall(nextProbeID, NewModelCallRecord(true, "m", 20, 10, 60, CallOK, nextHash, AirlockPassed))
		ledger.RecordRenderedCard(nextProbeID, nextHash)
		if got := ledger.CoverageSnapshot().BreakerState(); got != BreakerClosed {
			t.Fatalf("next probe did not close HalfOpen breaker: got %s, want closed", got)
		}
	})

	t.Run("stale_adopted_false_and_abort_cannot_reopen_unbound_half_open", func(t *testing.T) {
		now := time.Date(2026, 12, 23, 15, 0, 0, 0, time.UTC)
		ledger := tripAndReleaseHalfOpen(t, &now)

		// Two unrelated in-flight calls start BEFORE breaker opens.
		staleMismatch := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
		ledger.RecordModelCall(staleMismatch, NewModelCallRecord(true, "m", 20, 10, 80, CallOK, HashPayload("cand-1"), AirlockPassed))
		staleAbort := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
		ledger.RecordModelCall(staleAbort, NewModelCallRecord(true, "m", 20, 10, 80, CallOK, HashPayload("cand-2"), AirlockPassed))

		// Trip breaker OPEN with 5 failures.
		for range 5 {
			id := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
			ledger.RecordModelCall(id, NewModelCallRecord(true, "m", 10, 5, 50, CallTimeout, "", AirlockDegradedPlain))
			now = now.Add(10 * time.Second)
		}
		now = now.Add(11 * time.Minute)
		probeID := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
		if !ledger.AllowPaidGeneration(probeID, now) {
			t.Fatal("expected half-open probe admission")
		}
		ledger.ReleaseProbe(probeID, false)

		// Stale in-flight mismatch (adopted=false) and render abort MUST NOT re-open the breaker.
		ledger.RecordRenderedCard(staleMismatch, HashPayload("different-baseline"))
		if got := ledger.CoverageSnapshot().BreakerState(); got != BreakerHalfOpen {
			t.Fatalf("stale adopted=false completion re-opened unbound HalfOpen breaker: got %s, want half_open", got)
		}
		ledger.RecordRenderAborted(staleAbort)
		if got := ledger.CoverageSnapshot().BreakerState(); got != BreakerHalfOpen {
			t.Fatalf("stale render abort re-opened unbound HalfOpen breaker: got %s, want half_open", got)
		}

		// Subsequent probe MUST still be admitted immediately (no bogus cooldown) and can re-open if it fails.
		nextProbeID := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
		if !ledger.AllowPaidGeneration(nextProbeID, now) {
			t.Fatal("next half-open probe must be admitted immediately without bogus cooldown")
		}
		ledger.RecordModelCall(nextProbeID, NewModelCallRecord(true, "m", 20, 10, 60, CallTimeout, "", AirlockDegradedPlain))
		if got := ledger.CoverageSnapshot().BreakerState(); got != BreakerOpen {
			t.Fatalf("failed next probe did not re-open HalfOpen breaker: got %s, want open", got)
		}
	})

	t.Run("coverage_ratio_universal_denominator", func(t *testing.T) {
		ledger := NewActionLedger()
		if got := ledger.CoverageSnapshot().CoverageRatio(); got != 0 {
			t.Fatalf("empty CoverageRatio() = %v, want 0", got)
		}
		ledger.BeginAction("", "doc", "main", AudienceExternalHuman, true, EligibilityEligible)
		ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
		ledger.BeginAction("", "larkcli", "main", AudienceSelf, false, EligibilitySkippedSelfChat)
		snapFull := ledger.CoverageSnapshot()
		if snapFull.TotalEligibleExternal() != 2 || snapFull.CoveredCount() != 2 || snapFull.UncoveredBypassCount() != 0 || snapFull.CoverageRatio() != 1.0 {
			t.Fatalf("full coverage mismatch: %+v ratio=%v", snapFull, snapFull.CoverageRatio())
		}
		ledger.RecordUncoveredBypass("", "doc", "bash_cli", AudienceExternalHuman, "", "")
		ledger.RecordUncoveredBypass("", "im", "bash_cli", AudienceExternalHuman, "", "")
		ledger.RecordUncoveredBypass("", "im", "bash_cli", AudienceExternalHuman, "", "")
		snapGap := ledger.CoverageSnapshot()
		if snapGap.TotalEligibleExternal() != 5 || snapGap.CoveredCount() != 2 || snapGap.UncoveredBypassCount() != 3 || snapGap.CoverageRatio() != 0.4 {
			t.Fatalf("gap coverage mismatch: %+v ratio=%v", snapGap, snapGap.CoverageRatio())
		}
	})
}

func TestActionLedgerHalfOpenProbeHardeningAndClaimCLIObserveAtomicSingleUse(t *testing.T) {
	t.Run("half_open_rejects_empty_and_already_accounted_ids_without_wedging", func(t *testing.T) {
		now := time.Date(2026, 12, 23, 16, 0, 0, 0, time.UTC)
		ledger := NewActionLedger(
			WithLedgerClock(func() time.Time { return now }),
			WithBreakerThreshold(5),
			WithBreakerWindow(15*time.Minute),
			WithBreakerCooldown(10*time.Minute),
		)
		// Already-accounted doc action_id before tripping breaker.
		accountedID := ledger.BeginAction("", "doc", "main", AudienceExternalHuman, true, EligibilityEligible)
		candHash := HashPayload("already accounted")
		ledger.RecordModelCall(accountedID, NewModelCallRecord(true, "m", 10, 5, 20, CallOK, candHash, AirlockPassed))
		ledger.RecordRenderedCard(accountedID, candHash)
		if rec, ok := ledger.Get(accountedID); !ok || !rec.BreakerAccounted() {
			t.Fatalf("expected BreakerAccounted=true, got ok=%v rec=%+v", ok, rec)
		}

		// Trip breaker OPEN with 5 zero-render failures.
		for range 5 {
			id := ledger.BeginAction("", "doc", "main", AudienceExternalHuman, true, EligibilityEligible)
			ledger.RecordModelCall(id, NewModelCallRecord(true, "m", 10, 5, 20, CallTimeout, "", AirlockDegradedPlain))
			now = now.Add(10 * time.Second)
		}
		if ledger.CoverageSnapshot().BreakerState() != BreakerOpen {
			t.Fatalf("expected BreakerOpen, got %s", ledger.CoverageSnapshot().BreakerState())
		}

		// Past cooldown: empty actionID and already-accounted actionID MUST NOT enter or wedge HalfOpen.
		now = now.Add(11 * time.Minute)
		if ledger.AllowPaidGeneration("", now) {
			t.Fatal("AllowPaidGeneration(\"\") must be refused on HalfOpen transition")
		}
		if ledger.AllowPaidGeneration("   ", now) {
			t.Fatal("AllowPaidGeneration(whitespace) must be refused on HalfOpen transition")
		}
		if ledger.AllowPaidGeneration(accountedID, now) {
			t.Fatal("AllowPaidGeneration(alreadyAccountedID) must be refused on HalfOpen transition")
		}

		// A fresh unaccounted probe MUST immediately succeed, and after ReleaseProbe(false)
		// empty / alreadyAccountedID remain refused while a second fresh probe succeeds.
		probe1 := ledger.BeginAction("", "doc", "main", AudienceExternalHuman, true, EligibilityEligible)
		if !ledger.AllowPaidGeneration(probe1, now) {
			t.Fatal("fresh probe1 must be admitted immediately")
		}
		// Unrelated ReleaseProbe must NOT release probe1's slot.
		ledger.ReleaseProbe("obe_00000000000000000000000000000000", false)
		probeBlocked := ledger.BeginAction("", "doc", "main", AudienceExternalHuman, true, EligibilityEligible)
		if ledger.AllowPaidGeneration(probeBlocked, now) {
			t.Fatal("unrelated ReleaseProbe must not free active HalfOpen probe slot")
		}
		ledger.ReleaseProbe(probe1, false)
		if ledger.AllowPaidGeneration("", now) || ledger.AllowPaidGeneration(accountedID, now) || ledger.AllowPaidGeneration(probe1, now) {
			t.Fatal("empty, accounted, or released probe1 IDs must be refused in unbound HalfOpen")
		}
		probe2 := ledger.BeginAction("", "doc", "main", AudienceExternalHuman, true, EligibilityEligible)
		if !ledger.AllowPaidGeneration(probe2, now) {
			t.Fatal("fresh probe2 must be admitted after ReleaseProbe(probe1, false)")
		}
		h2 := HashPayload("probe2 ok")
		ledger.RecordModelCall(probe2, NewModelCallRecord(true, "m", 10, 5, 20, CallOK, h2, AirlockPassed))
		ledger.RecordRenderedCard(probe2, h2)
		if got := ledger.CoverageSnapshot().BreakerState(); got != BreakerClosed {
			t.Fatalf("probe2 did not close breaker: got %s", got)
		}
	})

	t.Run("claim_cli_observe_single_use_resolution_platform_and_race", func(t *testing.T) {
		ledger := NewActionLedger()
		matchIM := func(ch string) bool { return ch == "larkcli" || ch == "im" }
		matchDoc := func(ch string) bool { return ch == "doc" }

		// 1. IM receipt: single-use claim settles PlatformSent; 2nd replay fails.
		imID := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
		if !ledger.ClaimCLIObserve(imID, false, matchIM) {
			t.Fatal("first IM ClaimCLIObserve must succeed")
		}
		if rec, _ := ledger.Get(imID); rec.PlatformOutcome() != PlatformSent {
			t.Fatalf("claimed IM receipt platform = %s, want sent", rec.PlatformOutcome())
		}
		if ledger.ClaimCLIObserve(imID, false, matchIM) {
			t.Fatal("replayed IM ClaimCLIObserve must fail")
		}

		// 2. IM receipt already PlatformSent (e.g. sent via card) cannot be claimed by Bash CLI.
		imSentID := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
		ledger.RecordPlatformOutcome(imSentID, PlatformSent, "h1", "h1")
		if ledger.ClaimCLIObserve(imSentID, false, matchIM) {
			t.Fatal("already-sent IM receipt must not be claimable by Bash CLI")
		}

		// 3. Declined, withdrawn, and expired receipts must be rejected.
		for _, res := range []UserResolution{ResolutionDeclined, ResolutionWithdrawn, ResolutionExpired} {
			id := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
			ledger.RecordUserResolution(id, res, "")
			if ledger.ClaimCLIObserve(id, false, matchIM) {
				t.Fatalf("receipt with user resolution %s must be rejected", res)
			}
		}

		// 4. Doc receipt allows idempotent multi-block reuse within DefaultDocClaimWindow on the same
		//    target, rejects different targets and expired IDs, and rejects non-sent terminal outcomes.
		clock := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
		docLedger := NewActionLedger(WithLedgerClock(func() time.Time { return clock }))
		docSentID := docLedger.BeginAction("", "doc", "main", AudienceExternalHuman, true, EligibilityEligible)
		docLedger.RecordPlatformOutcome(docSentID, PlatformSent, "h2", "h2")
		if !docLedger.ClaimCLIObserveTarget(docSentID, true, "hash_doc_a", matchDoc) {
			t.Fatal("doc receipt with PlatformSent must allow first CLI observe claim")
		}
		if !docLedger.ClaimCLIObserveTarget(docSentID, true, "hash_doc_a", matchDoc) {
			t.Fatal("doc receipt must allow idempotent multi-block reuse within claim window on same target")
		}
		if docLedger.ClaimCLIObserveTarget(docSentID, true, "hash_doc_b", matchDoc) {
			t.Fatal("doc receipt must reject cross-document target reuse")
		}
		clock = clock.Add(DefaultDocClaimWindow + time.Second)
		if docLedger.ClaimCLIObserveTarget(docSentID, true, "hash_doc_a", matchDoc) {
			t.Fatal("doc receipt must reject claim after DefaultDocClaimWindow expires")
		}
		for _, badPlat := range []PlatformOutcome{PlatformRefused, PlatformUnavailable, PlatformAlreadyDelivered, PlatformUncoveredBypass} {
			id := ledger.BeginAction("", "doc", "main", AudienceExternalHuman, true, EligibilityEligible)
			ledger.RecordPlatformOutcome(id, badPlat, "", "")
			if ledger.ClaimCLIObserve(id, true, matchDoc) {
				t.Fatalf("doc receipt with platform %s must be rejected", badPlat)
			}
		}

		// 5. Concurrent TOCTOU double-claim race: strictly 1 winner across 16 goroutines.
		raceID := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
		const workers = 16
		start := make(chan struct{})
		var winners atomic.Int32
		var wg sync.WaitGroup
		wg.Add(workers)
		for range workers {
			go func() {
				defer wg.Done()
				<-start
				if ledger.ClaimCLIObserve(raceID, false, matchIM) {
					winners.Add(1)
				}
			}()
		}
		close(start)
		wg.Wait()
		if got := winners.Load(); got != 1 {
			t.Fatalf("concurrent ClaimCLIObserve winners = %d, want 1", got)
		}
	})

	t.Run("direct_breaker_state_nil_and_non_mutating", func(t *testing.T) {
		var nilLedger *ActionLedger
		if got := nilLedger.BreakerState(); got != BreakerClosed {
			t.Fatalf("nil ActionLedger.BreakerState() = %s, want closed", got)
		}
		now := time.Date(2026, 12, 23, 17, 0, 0, 0, time.UTC)
		ledger := NewActionLedger(
			WithLedgerClock(func() time.Time { return now }),
			WithBreakerThreshold(5),
			WithBreakerWindow(15*time.Minute),
			WithBreakerCooldown(10*time.Minute),
		)
		if got := ledger.BreakerState(); got != BreakerClosed {
			t.Fatalf("initial BreakerState() = %s, want closed", got)
		}
		for range 5 {
			id := ledger.BeginAction("", "doc", "main", AudienceExternalHuman, true, EligibilityEligible)
			ledger.RecordModelCall(id, NewModelCallRecord(true, "m", 10, 5, 20, CallTimeout, "", AirlockDegradedPlain))
			now = now.Add(5 * time.Second)
		}
		if got := ledger.BreakerState(); got != BreakerOpen {
			t.Fatalf("tripped BreakerState() = %s, want open", got)
		}
		// Reading BreakerState past cooldown MUST NOT transition Open -> HalfOpen.
		now = now.Add(11 * time.Minute)
		if got := ledger.BreakerState(); got != BreakerOpen {
			t.Fatalf("non-mutating BreakerState() after cooldown = %s, want open", got)
		}
	})

	t.Run("record_shadow_model_call_stamps_metrics_without_tripping_breaker", func(t *testing.T) {
		now := time.Date(2026, 12, 23, 17, 30, 0, 0, time.UTC)
		ledger := NewActionLedger(
			WithLedgerClock(func() time.Time { return now }),
			WithBreakerThreshold(5),
			WithBreakerWindow(15*time.Minute),
			WithBreakerCooldown(10*time.Minute),
		)
		var lastID string
		for i := range 6 {
			id := ledger.BeginAction("", "doc", "main", AudienceExternalHuman, false, EligibilityEligible)
			lastID = id
			callOutcome := CallTimeout
			airlockOutcome := AirlockDegradedPlain
			if i%2 == 1 {
				callOutcome = CallOK
				airlockOutcome = AirlockRejectedFabricatedURL
			}
			ledger.RecordShadowModelCall(id, NewModelCallRecord(true, "shadow-m", 30, 12, 45, callOutcome, HashPayload("cand"), airlockOutcome))
			now = now.Add(5 * time.Second)
		}
		rec, ok := ledger.Get(lastID)
		if !ok || !rec.ModelCalled() || rec.ModelName() != "shadow-m" || rec.BreakerAccounted() ||
			rec.AirlockOutcome() != AirlockRejectedFabricatedURL {
			t.Fatalf("RecordShadowModelCall receipt mismatch: ok=%v called=%v model=%q accounted=%v airlock=%s",
				ok, rec.ModelCalled(), rec.ModelName(), rec.BreakerAccounted(), rec.AirlockOutcome())
		}
		snap := ledger.CoverageSnapshot()
		if snap.BreakerState() != BreakerClosed || snap.PaidModelCalls() != 6 || snap.PaidZeroRenderCount() != 0 {
			t.Fatalf("RecordShadowModelCall corrupted breaker or zero-render count: state=%s paid=%d zeroRender=%d",
				snap.BreakerState(), snap.PaidModelCalls(), snap.PaidZeroRenderCount())
		}

		// Shadow IM cards also invoke RecordRenderedCard(baseline) or RecordRenderAborted after
		// RecordShadowModelCall; neither may set ComposedAdopted, account breaker failures, or
		// inflate PaidZeroRenderCount.
		for i := range 6 {
			id := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, false, EligibilityEligible)
			candHash := HashPayload("shadow rewrite candidate")
			baseHash := HashPayload("original baseline")
			if i == 0 {
				baseHash = candHash // even matching text in shadow must not mark ComposedAdopted
			}
			ledger.RecordShadowModelCall(id, NewModelCallRecord(true, "shadow-m", 20, 10, 30, CallOK, candHash, AirlockPassed))
			if i%2 == 0 {
				ledger.RecordRenderedCard(id, baseHash)
			} else {
				ledger.RecordRenderAborted(id)
			}
			r, ok := ledger.Get(id)
			if !ok || r.ComposedAdopted() || r.BreakerAccounted() {
				t.Fatalf("shadow render/abort %d corrupted receipt: ok=%v adopted=%v accounted=%v", i, ok, r.ComposedAdopted(), r.BreakerAccounted())
			}
			now = now.Add(5 * time.Second)
		}
		snapAfter := ledger.CoverageSnapshot()
		if snapAfter.BreakerState() != BreakerClosed || snapAfter.RenderedComposedCount() != 0 || snapAfter.PaidZeroRenderCount() != 0 {
			t.Fatalf("shadow render/abort tripped breaker or counters: %+v", snapAfter)
		}
	})
}

func TestActionLedgerShadowBreakerIsolationRapid(t *testing.T) {
	callOutcomes := []CallOutcome{CallOK, CallTimeout, CallError, CallTruncated}
	airlockOutcomes := []AirlockOutcome{AirlockPassed, AirlockRejectedFabricatedURL, AirlockRejectedMentionOrSlot, AirlockDegradedPlain}

	rapid.Check(t, func(rt *rapid.T) {
		now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
		threshold := rapid.IntRange(2, 6).Draw(rt, "threshold")
		ledger := NewActionLedger(
			WithLedgerCapacity(64),
			WithLedgerClock(func() time.Time { return now }),
			WithBreakerThreshold(threshold),
			WithBreakerWindow(15*time.Minute),
			WithBreakerCooldown(10*time.Minute),
			WithBreakerProbeTTL(45*time.Second),
		)

		var shadowIDs []string
		var enforcePending []string
		var enforceBreakerFailures int
		enforceZeroRenderIDs := make(map[string]bool)
		var activeProbeID string
		var activeProbeDeadline time.Time
		var activeProbeCandHash string

		steps := rapid.IntRange(5, 45).Draw(rt, "steps")
		for range steps {
			op := rapid.SampledFrom([]string{
				"shadow_call",
				"shadow_render",
				"shadow_abort",
				"shadow_breaker_read",
				"enforce_attempt",
				"enforce_settle",
				"enforce_withdraw",
				"advance_clock",
			}).Draw(rt, "op")

			switch op {
			case "shadow_call":
				id := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, false, EligibilityEligible)
				shadowIDs = append(shadowIDs, id)
				co := rapid.SampledFrom(callOutcomes).Draw(rt, "shadow_call_outcome")
				ao := rapid.SampledFrom(airlockOutcomes).Draw(rt, "shadow_airlock_outcome")
				candHash := HashPayload("shadow-cand-" + id)
				ledger.RecordShadowModelCall(id, NewModelCallRecord(true, "shadow-m", 30, 12, 25, co, candHash, ao, "shadow caveat"))

			case "shadow_render":
				if len(shadowIDs) == 0 {
					continue
				}
				id := rapid.SampledFrom(shadowIDs).Draw(rt, "shadow_render_id")
				if rapid.Bool().Draw(rt, "match_candidate") {
					ledger.RecordRenderedCard(id, HashPayload("shadow-cand-"+id))
				} else {
					ledger.RecordRenderedCard(id, HashPayload("baseline-"+id))
				}

			case "shadow_abort":
				if len(shadowIDs) == 0 {
					continue
				}
				id := rapid.SampledFrom(shadowIDs).Draw(rt, "shadow_abort_id")
				ledger.RecordRenderAborted(id)

			case "shadow_breaker_read":
				before := ledger.BreakerState()
				after := ledger.BreakerState()
				if before != after {
					rt.Fatalf("read-only BreakerState mutated state: %s -> %s", before, after)
				}

			case "enforce_attempt":
				id := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
				beforeState := ledger.BreakerState()
				allowed := ledger.AllowPaidGeneration(id, now)
				if !allowed {
					// If an active HalfOpen probe expired on this call, clear our tracked probe.
					if activeProbeID != "" && !now.Before(activeProbeDeadline) && ledger.BreakerState() == BreakerOpen {
						activeProbeID = ""
						activeProbeDeadline = time.Time{}
						activeProbeCandHash = ""
					}
					continue
				}
				candHash := HashPayload("enforce-cand-" + id)
				if beforeState == BreakerOpen || (beforeState == BreakerHalfOpen && activeProbeID == "") {
					activeProbeID = id
					activeProbeDeadline = now.Add(45 * time.Second)
					activeProbeCandHash = candHash
				}
				mode := rapid.SampledFrom([]string{"ok_pending", "fail_call", "fail_airlock", "release_panic"}).Draw(rt, "enforce_mode")
				switch mode {
				case "ok_pending":
					ledger.RecordModelCall(id, NewModelCallRecord(true, "enf-m", 50, 20, 40, CallOK, candHash, AirlockPassed))
					enforcePending = append(enforcePending, id)
				case "fail_call":
					ledger.RecordModelCall(id, NewModelCallRecord(true, "enf-m", 50, 0, 40, CallTimeout, "", AirlockDegradedPlain))
					enforceBreakerFailures++
					enforceZeroRenderIDs[id] = true
					if id == activeProbeID {
						activeProbeID = ""
						if ledger.BreakerState() != BreakerOpen {
							rt.Fatalf("failed HalfOpen probe must re-open breaker, got %s", ledger.BreakerState())
						}
					}
				case "fail_airlock":
					ledger.RecordModelCall(id, NewModelCallRecord(true, "enf-m", 50, 20, 40, CallOK, candHash, AirlockRejectedFabricatedURL))
					enforceBreakerFailures++
					enforceZeroRenderIDs[id] = true
					if id == activeProbeID {
						activeProbeID = ""
						if ledger.BreakerState() != BreakerOpen {
							rt.Fatalf("airlock-rejected HalfOpen probe must re-open breaker, got %s", ledger.BreakerState())
						}
					}
				case "release_panic":
					ledger.ReleaseProbe(id, true)
					enforceBreakerFailures++
					if id == activeProbeID {
						activeProbeID = ""
						if ledger.BreakerState() != BreakerOpen {
							rt.Fatalf("panicked HalfOpen probe must re-open breaker, got %s", ledger.BreakerState())
						}
					}
				}

			case "enforce_settle":
				if len(enforcePending) == 0 {
					continue
				}
				idx := rapid.IntRange(0, len(enforcePending)-1).Draw(rt, "settle_idx")
				id := enforcePending[idx]
				enforcePending = append(enforcePending[:idx], enforcePending[idx+1:]...)
				settleKind := rapid.SampledFrom([]string{"render_match", "render_mismatch", "abort"}).Draw(rt, "settle_kind")
				switch settleKind {
				case "render_match":
					ledger.RecordRenderedCard(id, HashPayload("enforce-cand-"+id))
					if id == activeProbeID {
						activeProbeID = ""
						if ledger.BreakerState() != BreakerClosed {
							rt.Fatalf("adopted HalfOpen probe must close breaker, got %s", ledger.BreakerState())
						}
					}
				case "render_mismatch":
					ledger.RecordRenderedCard(id, HashPayload("different-baseline-"+id))
					enforceBreakerFailures++
					enforceZeroRenderIDs[id] = true
					if id == activeProbeID {
						activeProbeID = ""
						if ledger.BreakerState() != BreakerOpen {
							rt.Fatalf("mismatch-rendered HalfOpen probe must re-open breaker, got %s", ledger.BreakerState())
						}
					}
				case "abort":
					ledger.RecordRenderAborted(id)
					enforceBreakerFailures++
					enforceZeroRenderIDs[id] = true
					if id == activeProbeID {
						activeProbeID = ""
						if ledger.BreakerState() != BreakerOpen {
							rt.Fatalf("aborted HalfOpen probe must re-open breaker, got %s", ledger.BreakerState())
						}
					}
				}

			case "enforce_withdraw":
				if len(enforcePending) == 0 {
					continue
				}
				idx := rapid.IntRange(0, len(enforcePending)-1).Draw(rt, "withdraw_idx")
				id := enforcePending[idx]
				enforcePending = append(enforcePending[:idx], enforcePending[idx+1:]...)
				ledger.RecordUserResolution(id, ResolutionWithdrawn, "")
				ledger.ReleaseProbe(id, false)
				enforceZeroRenderIDs[id] = true
				if id == activeProbeID {
					activeProbeID = ""
				}

			case "advance_clock":
				secs := rapid.IntRange(1, 720).Draw(rt, "advance_secs")
				now = now.Add(time.Duration(secs) * time.Second)
			}

			// Core shadow isolation invariants checked after EVERY step:
			for _, sid := range shadowIDs {
				if rec, ok := ledger.Get(sid); ok {
					if rec.CoveredByPrimitive() || rec.ComposedAdopted() || rec.BreakerAccounted() {
						rt.Fatalf("shadow receipt %s violated isolation: covered=%v adopted=%v accounted=%v",
							sid, rec.CoveredByPrimitive(), rec.ComposedAdopted(), rec.BreakerAccounted())
					}
				}
			}
			snap := ledger.CoverageSnapshot()
			if enforceBreakerFailures == 0 && snap.BreakerState() != BreakerClosed {
				rt.Fatalf("shadow traffic or owner withdrawals tripped breaker with 0 enforce failures: state=%s", snap.BreakerState())
			}
			wantZeroRenders := 0
			for eid := range enforceZeroRenderIDs {
				if _, ok := ledger.Get(eid); ok {
					wantZeroRenders++
				}
			}
			if snap.PaidZeroRenderCount() != wantZeroRenders {
				rt.Fatalf("shadow traffic inflated PaidZeroRenderCount: got=%d want=%d (enforce-only)",
					snap.PaidZeroRenderCount(), wantZeroRenders)
			}
			if activeProbeID != "" && now.Before(activeProbeDeadline) && snap.BreakerState() != BreakerHalfOpen {
				rt.Fatalf("shadow traffic disturbed in-flight HalfOpen probe %s: state=%s", activeProbeID, snap.BreakerState())
			}
		}

		// If a HalfOpen probe is still in flight at end of sequence, verify completing it cleanly closes the breaker.
		if activeProbeID != "" && now.Before(activeProbeDeadline) {
			if rec, ok := ledger.Get(activeProbeID); ok && !rec.BreakerAccounted() && rec.ModelCalled() && rec.AirlockOutcome() == AirlockPassed {
				ledger.RecordRenderedCard(activeProbeID, activeProbeCandHash)
				if ledger.BreakerState() != BreakerClosed {
					rt.Fatalf("completing in-flight HalfOpen probe %s failed to close breaker: state=%s", activeProbeID, ledger.BreakerState())
				}
			}
		}
	})
}

func TestActionLedgerShadowBreakerInterleavingRegression(t *testing.T) {
	// Saved regression: interleaved shadow model calls, shadow baseline renders, shadow aborts,
	// and an in-flight enforce HalfOpen probe must never trip or wedge the circuit breaker.
	now := time.Date(2026, 12, 24, 11, 0, 0, 0, time.UTC)
	ledger := NewActionLedger(
		WithLedgerClock(func() time.Time { return now }),
		WithBreakerThreshold(2),
		WithBreakerWindow(15*time.Minute),
		WithBreakerCooldown(10*time.Minute),
	)

	// 1. Five shadow calls followed immediately by baseline card renders / aborts keep breaker CLOSED.
	for i := range 5 {
		sid := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, false, EligibilityEligible)
		ledger.RecordShadowModelCall(sid, NewModelCallRecord(true, "shadow-m", 40, 15, 20, CallOK, HashPayload("shadow-"+sid), AirlockPassed))
		if i%2 == 0 {
			ledger.RecordRenderedCard(sid, HashPayload("baseline-"+sid))
		} else {
			ledger.RecordRenderAborted(sid)
		}
		now = now.Add(3 * time.Second)
	}
	if snap := ledger.CoverageSnapshot(); snap.BreakerState() != BreakerClosed || snap.PaidZeroRenderCount() != 0 {
		t.Fatalf("shadow interleaving corrupted closed breaker: %+v", snap)
	}

	// 2. Two enforce failures trip OPEN; after cooldown, enforce opens HalfOpen probe while shadow
	//    renders & aborts interleave; completing the probe closes the breaker.
	for range 2 {
		eid := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
		if !ledger.AllowPaidGeneration(eid, now) {
			t.Fatal("expected Closed breaker to admit enforce call")
		}
		ledger.RecordModelCall(eid, NewModelCallRecord(true, "enf-m", 40, 0, 20, CallTimeout, "", AirlockDegradedPlain))
		now = now.Add(3 * time.Second)
	}
	if ledger.BreakerState() != BreakerOpen {
		t.Fatalf("expected BreakerOpen, got %s", ledger.BreakerState())
	}

	now = now.Add(11 * time.Minute)
	probeID := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
	if !ledger.AllowPaidGeneration(probeID, now) {
		t.Fatal("expected HalfOpen probe admission after cooldown")
	}
	probeHash := HashPayload("probe-composed-body")
	ledger.RecordModelCall(probeID, NewModelCallRecord(true, "enf-m", 40, 15, 20, CallOK, probeHash, AirlockPassed))

	// Interleave shadow call + render + abort during active HalfOpen probe.
	sidMid := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, false, EligibilityEligible)
	ledger.RecordShadowModelCall(sidMid, NewModelCallRecord(true, "shadow-m", 20, 10, 10, CallOK, HashPayload("mid-shadow"), AirlockPassed))
	ledger.RecordRenderedCard(sidMid, HashPayload("mid-baseline"))
	ledger.RecordRenderAborted(sidMid)
	if ledger.BreakerState() != BreakerHalfOpen {
		t.Fatalf("interleaved shadow disturbed HalfOpen probe: got %s", ledger.BreakerState())
	}

	ledger.RecordRenderedCard(probeID, probeHash)
	if ledger.BreakerState() != BreakerClosed {
		t.Fatalf("completing probe did not close breaker: got %s", ledger.BreakerState())
	}
}
