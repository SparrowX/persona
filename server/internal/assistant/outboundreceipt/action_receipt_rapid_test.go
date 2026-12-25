package outboundreceipt

import (
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestActionLedgerMultiBlockDocClaimProperty(t *testing.T) {
	var (
		imReplayObserved      int
		docMultiReclaimCount  int
		shadowMultiReclaimCnt int
		claimableIterations   int
		totalIterations       int
	)
	rapid.Check(t, func(t *rapid.T) {
		totalIterations++
		base := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
		now := base
		ledger := NewActionLedger(
			WithLedgerClock(func() time.Time { return now }),
			WithDocClaimWindow(DefaultDocClaimWindow),
		)

		isDoc := rapid.Bool().Draw(t, "isDoc")
		channel := "larkcli"
		if isDoc {
			channel = "doc"
		}
		// Weight claimable setups so >60% of iterations exercise live multi-step claim lifecycles
		// (both IM single-claim replay and doc multi-block reclaim across enforce/shadow/verbatim),
		// while still fuzzing all terminal rejection states.
		claimableSetup := rapid.IntRange(1, 100).Draw(t, "claimableRoll") <= 75
		var (
			covered    bool
			elig       EligibilityOutcome
			resolution UserResolution
			initPlat   PlatformOutcome
		)
		audience := AudienceExternalHuman
		if rapid.IntRange(1, 5).Draw(t, "selfAudienceRoll") == 1 {
			audience = AudienceSelf
		}
		if claimableSetup {
			if isDoc {
				covered = rapid.Bool().Draw(t, "coveredDoc")
				elig = rapid.SampledFrom([]EligibilityOutcome{
					EligibilityEligible,
					EligibilitySkippedVerbatim,
					EligibilitySkippedOther,
					EligibilitySkippedBreakerOpen,
					EligibilitySkippedNoModel,
				}).Draw(t, "eligDoc")
				initPlat = rapid.SampledFrom([]PlatformOutcome{PlatformNone, PlatformSent}).Draw(t, "initPlatDoc")
			} else {
				covered = true
				elig = EligibilityEligible
				initPlat = PlatformNone
			}
			resolution = rapid.SampledFrom([]UserResolution{
				ResolutionPending,
				ResolutionAllowedUnedited,
				ResolutionAllowedEdited,
			}).Draw(t, "resOK")
		} else {
			covered = rapid.Bool().Draw(t, "coveredAny")
			elig = rapid.SampledFrom([]EligibilityOutcome{
				EligibilityEligible,
				EligibilitySkippedVerbatim,
				EligibilitySkippedOther,
				EligibilitySkippedBreakerOpen,
				EligibilitySkippedNoModel,
				EligibilitySkippedModeOff,
			}).Draw(t, "eligAny")
			resolution = rapid.SampledFrom([]UserResolution{
				ResolutionPending,
				ResolutionAllowedUnedited,
				ResolutionAllowedEdited,
				ResolutionDeclined,
				ResolutionWithdrawn,
				ResolutionExpired,
			}).Draw(t, "resAny")
			initPlat = rapid.SampledFrom([]PlatformOutcome{
				PlatformNone,
				PlatformSent,
				PlatformRefused,
				PlatformUnavailable,
				PlatformAlreadyDelivered,
				PlatformUncoveredBypass,
			}).Draw(t, "initPlatAny")
		}

		id := ledger.BeginAction("", channel, "main", audience, covered, elig)
		if resolution != ResolutionPending {
			ledger.RecordUserResolution(id, resolution, "")
		}
		if initPlat != PlatformNone {
			ledger.RecordPlatformOutcome(id, initPlat, "", "")
		}

		preBoundTarget := rapid.SampledFrom([]string{"", "doc_hash_a"}).Draw(t, "preBoundTarget")
		if isDoc && preBoundTarget != "" {
			ledger.SetDocTargetHash(id, preBoundTarget)
		}

		matchIM := func(ch string) bool { return ch == "larkcli" || ch == "im" }
		matchDoc := func(ch string) bool { return ch == "doc" }

		// Cross-channel claim MUST always fail regardless of state.
		if isDoc && ledger.ClaimCLIObserveTarget(id, false, "", matchIM) {
			t.Fatal("doc receipt claimed as IM")
		}
		if !isDoc && ledger.ClaimCLIObserveTarget(id, true, "doc_hash_a", matchDoc) {
			t.Fatal("IM receipt claimed as doc")
		}
		// Forged/unknown ID MUST always fail.
		if ledger.ClaimCLIObserveTarget("obe_ffffffffffffffffffffffffffffffff", isDoc, "doc_hash_a", matchDoc) {
			t.Fatal("unknown/forged action_id was accepted")
		}

		resolutionOK := resolution != ResolutionDeclined && resolution != ResolutionWithdrawn && resolution != ResolutionExpired
		boundTarget := preBoundTarget
		imClaimed := false
		docClaimSuccesses := 0
		var firstDocSnap CoverageSnapshot
		hasFirstDocSnap := false

		minAttempts := 1
		if claimableSetup {
			minAttempts = 2
			claimableIterations++
		}
		attempts := rapid.IntRange(minAttempts, 5).Draw(t, "attempts")
		for step := range attempts {
			maxStepSec := 240
			if !claimableSetup {
				maxStepSec = 500
			}
			advanceSec := rapid.IntRange(0, maxStepSec).Draw(t, "advanceSec")
			now = now.Add(time.Duration(advanceSec) * time.Second)
			obsChoices := []string{"", "doc_hash_a", "doc_hash_a", "doc_hash_b"}
			obsTarget := rapid.SampledFrom(obsChoices).Draw(t, "obsTarget")

			var want bool
			if !isDoc {
				want = covered && resolutionOK && initPlat == PlatformNone && !imClaimed
			} else {
				eligOK := elig != EligibilitySkippedModeOff
				platOK := initPlat == PlatformNone || initPlat == PlatformSent
				withinWindow := now.Sub(base) <= DefaultDocClaimWindow
				targetOK := obsTarget == "" || boundTarget == "" || boundTarget == obsTarget
				want = eligOK && resolutionOK && platOK && withinWindow && targetOK
			}

			matchFn := matchIM
			if isDoc {
				matchFn = matchDoc
			}
			got := ledger.ClaimCLIObserveTarget(id, isDoc, obsTarget, matchFn)
			if got != want {
				t.Fatalf("step %d: ClaimCLIObserveTarget(isDoc=%v covered=%v elig=%s res=%s initPlat=%s elapsed=%s bound=%q obs=%q) = %v, want %v",
					step, isDoc, covered, elig, resolution, initPlat, now.Sub(base), boundTarget, obsTarget, got, want)
			}
			if got {
				if !isDoc {
					imClaimed = true
				} else {
					docClaimSuccesses++
					if boundTarget == "" && obsTarget != "" {
						boundTarget = obsTarget
					}
				}
			} else if !isDoc && imClaimed {
				imReplayObserved++
			}

			snap := ledger.CoverageSnapshot()
			if snap.CoveredCount() > snap.TotalEligibleExternal() {
				t.Fatalf("covered %d exceeded total %d", snap.CoveredCount(), snap.TotalEligibleExternal())
			}
			if r := snap.CoverageRatio(); r < 0 || r > 1 {
				t.Fatalf("CoverageRatio out of [0,1]: %v", r)
			}
			// Repeated idempotent doc reclaims MUST NEVER change denominator, covered, or bypass counts.
			if isDoc && got {
				if !hasFirstDocSnap {
					firstDocSnap = snap
					hasFirstDocSnap = true
				} else {
					docMultiReclaimCount++
					if !covered && elig == EligibilityEligible {
						shadowMultiReclaimCnt++
					}
					if snap.TotalEligibleExternal() != firstDocSnap.TotalEligibleExternal() ||
						snap.CoveredCount() != firstDocSnap.CoveredCount() ||
						snap.UncoveredBypassCount() != firstDocSnap.UncoveredBypassCount() {
						t.Fatalf("idempotent doc reclaim mutated snapshot: before=(%d,%d,%d) after=(%d,%d,%d)",
							firstDocSnap.TotalEligibleExternal(), firstDocSnap.CoveredCount(), firstDocSnap.UncoveredBypassCount(),
							snap.TotalEligibleExternal(), snap.CoveredCount(), snap.UncoveredBypassCount())
					}
				}
			}
		}

		// After window expiry, doc claim MUST fail even on the bound target.
		if isDoc {
			now = base.Add(DefaultDocClaimWindow + time.Second)
			if ledger.ClaimCLIObserveTarget(id, true, boundTarget, matchDoc) {
				t.Fatal("expired doc receipt was unexpectedly accepted")
			}
		}
	})
	if claimableIterations*100 < totalIterations*60 {
		t.Fatalf("claimable iterations too sparse: %d/%d", claimableIterations, totalIterations)
	}
	if imReplayObserved == 0 || docMultiReclaimCount == 0 || shadowMultiReclaimCnt == 0 {
		t.Fatalf("rapid generator missed critical paths: imReplay=%d docReclaim=%d shadowReclaim=%d",
			imReplayObserved, docMultiReclaimCount, shadowMultiReclaimCnt)
	}
}

func TestActionLedgerMultiBlockDocClaimSavedRegressions(t *testing.T) {
	matchDoc := func(ch string) bool { return ch == "doc" }
	matchIM := func(ch string) bool { return ch == "larkcli" || ch == "im" }

	t.Run("multi_block_doc_reuse_within_window_no_double_count", func(t *testing.T) {
		now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
		ledger := NewActionLedger(WithLedgerClock(func() time.Time { return now }))
		id := ledger.BeginAction("", "doc", "main", AudienceExternalHuman, true, EligibilityEligible)

		for i := range 3 {
			now = now.Add(2 * time.Minute)
			if !ledger.ClaimCLIObserveTarget(id, true, "hash_doc_1", matchDoc) {
				t.Fatalf("block write %d should reuse doc action_id within window", i+1)
			}
		}
		// Different doc target MUST fail.
		if ledger.ClaimCLIObserveTarget(id, true, "hash_doc_2", matchDoc) {
			t.Fatal("cross-document target reuse must be rejected")
		}
		// Past 15m expiry MUST fail.
		now = now.Add(DefaultDocClaimWindow)
		if ledger.ClaimCLIObserveTarget(id, true, "hash_doc_1", matchDoc) {
			t.Fatal("expired doc action_id must be rejected")
		}
		snap := ledger.CoverageSnapshot()
		if snap.TotalEligibleExternal() != 1 || snap.CoveredCount() != 1 || snap.UncoveredBypassCount() != 0 {
			t.Fatalf("multi-block reuse double-counted snapshot: %+v", snap)
		}
	})

	t.Run("verbatim_private_ineligible_and_mode_shadow_doc_receipts_no_false_bypass", func(t *testing.T) {
		now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
		ledger := NewActionLedger(WithLedgerClock(func() time.Time { return now }))

		verbatimID := ledger.BeginAction("", "doc", "main", AudienceExternalHuman, false, EligibilitySkippedVerbatim)
		privateID := ledger.BeginAction("", "doc", "main", AudienceSelf, false, EligibilitySkippedOther)
		ineligibleID := ledger.BeginAction("", "doc", "main", AudienceExternalHuman, false, EligibilitySkippedOther)
		shadowID := ledger.BeginAction("", "doc", "main", AudienceExternalHuman, false, EligibilityEligible)
		modeOffID := ledger.BeginAction("", "doc", "main", AudienceExternalHuman, false, EligibilitySkippedModeOff)

		for name, id := range map[string]string{
			"verbatim":   verbatimID,
			"private":    privateID,
			"ineligible": ineligibleID,
			"shadow":     shadowID,
		} {
			for block := range 3 {
				if !ledger.ClaimCLIObserveTarget(id, true, "h_"+name, matchDoc) {
					t.Fatalf("%s doc receipt block #%d must be claimable", name, block+1)
				}
			}
		}
		if ledger.ClaimCLIObserveTarget(modeOffID, true, "h_off", matchDoc) {
			t.Fatal("ModeOff doc receipt must remain unclaimable")
		}
		// IM single-claim remains strict.
		imID := ledger.BeginAction("", "larkcli", "main", AudienceExternalHuman, true, EligibilityEligible)
		if !ledger.ClaimCLIObserveTarget(imID, false, "", matchIM) {
			t.Fatal("first IM claim must succeed")
		}
		if ledger.ClaimCLIObserveTarget(imID, false, "", matchIM) {
			t.Fatal("second IM claim must fail")
		}
		snap := ledger.CoverageSnapshot()
		if snap.UncoveredBypassCount() != 0 {
			t.Fatalf("legitimate prepared/shadow receipts must not record uncovered_bypass, got %d", snap.UncoveredBypassCount())
		}
		if snap.TotalEligibleExternal() != 5 || snap.CoveredCount() != 1 {
			t.Fatalf("snapshot mismatch: total=%d covered=%d (want total=5 external actions once each [verbatim+ineligible+shadow+modeOff+IM], covered=1 [IM only])",
				snap.TotalEligibleExternal(), snap.CoveredCount())
		}
	})
}
