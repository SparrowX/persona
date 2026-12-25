package taskworkspace

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
	"pgregory.net/rapid"
)

// propertyFactStore builds an authorized active cycle without a *testing.T so rapid iterations can use it.
func propertyFactStore(rt *rapid.T) *okrStore {
	records := newMemoryRecords()
	s := newOKRStore(records)
	s.now = func() time.Time { return time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC) }
	ctx := context.Background()
	if _, err := s.setControls(ctx, okrwire.ControlsPatch{
		DirectionID:          okrwire.DirectionID(factTestDirection),
		TenureID:             okrwire.TenureID(factTestTenure),
		TargetAccepted:       okrBool(true),
		CollectionAuthorized: okrBool(true),
	}); err != nil {
		rt.Fatalf("authorize: %v", err)
	}
	if _, err := s.saveCycle(ctx, okrCycleRequest(factTestDirection, factTestTenure, factTestCycle, okrwire.CycleStatusActive)); err != nil {
		rt.Fatalf("save cycle: %v", err)
	}
	return s
}

func propertyCurrentSeries(rt *rapid.T, s *okrStore) okrwire.SeriesState {
	rt.Helper()
	board, err := s.board(context.Background(), okrwire.DirectionQuery{
		DirectionID: okrwire.DirectionID(factTestDirection),
		TenureID:    okrwire.TenureID(factTestTenure),
	})
	if err != nil {
		rt.Fatalf("board: %v", err)
	}
	for _, metric := range board.Metrics {
		for _, series := range metric.Series {
			if series.Series.ID == "primary" {
				return series
			}
		}
	}
	rt.Fatalf("primary series missing from board")
	return okrwire.SeriesState{}
}

// TestRapidProtectionIsOneWay generates a random number of ordinary writes before and after the bound
// collection enables protection. The boundary is monotonic: pre-enable writes commit, every post-enable
// ordinary observation/artifact is rejected, and the protection record is never removed or re-created.
func TestRapidProtectionIsOneWay(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		s := propertyFactStore(rt)
		ctx := context.Background()
		preCount := rapid.IntRange(0, 3).Draw(rt, "pre_writes")
		postCount := rapid.IntRange(0, 3).Draw(rt, "post_writes")

		for i := 0; i < preCount; i++ {
			_, err := s.recordObservation(ctx, okrObservationRequest(
				factTestDirection, factTestTenure, factTestCycle,
				fmt.Sprintf("pre-%d", i), "head", uint64(i+1), float64(10+i)))
			if err != nil {
				rt.Fatalf("pre-protection observation %d: %v", i, err)
			}
		}

		op, enabled, err := s.protectionEnableOp(ctx, factTestDirection, factTestTenure, factTestCycle)
		if err != nil || !enabled {
			rt.Fatalf("enable protection: enabled=%v err=%v", enabled, err)
		}
		if err := s.commit(ctx, []modapi.RecordOperation{op}); err != nil {
			rt.Fatalf("commit protection: %v", err)
		}
		state, _, err := s.protection(ctx, factTestDirection, factTestTenure)
		if err != nil || state == nil || state.Cycle != factTestCycle {
			rt.Fatalf("protection state after enable = %+v err=%v", state, err)
		}
		if _, enabledAgain, err := s.protectionEnableOp(ctx, factTestDirection, factTestTenure, factTestCycle); err != nil || enabledAgain {
			rt.Fatalf("second enable must be an idempotent no-op: enabled=%v err=%v", enabledAgain, err)
		}

		for i := 0; i < postCount; i++ {
			_, err := s.recordObservation(ctx, okrObservationRequest(
				factTestDirection, factTestTenure, factTestCycle,
				fmt.Sprintf("post-obs-%d", i), "head", uint64(100+i), float64(20+i)))
			if !errors.Is(err, errOKRProtected) {
				rt.Fatalf("post-protection observation %d err=%v, want protected", i, err)
			}
			_, err = s.ingestArtifact(ctx, factBenchmark(fmt.Sprintf("post-art-%d", i), time.Now(), 90))
			if !errors.Is(err, errOKRProtected) {
				rt.Fatalf("post-protection artifact %d err=%v, want protected", i, err)
			}
		}

		final, _, err := s.protection(ctx, factTestDirection, factTestTenure)
		if err != nil || final == nil || final.Cycle != factTestCycle {
			rt.Fatalf("protection must survive all ordinary writes: %+v err=%v", final, err)
		}
	})
}

// TestRapidFactBatchOutOfOrderReplayAndCoherence generates reports with random distinct measurement times and
// arrives them in index order, then verifies the authoritative current observation resolves to the latest
// measurement batch, every index points at its own coherent snapshot, and replay stays idempotent.
func TestRapidFactBatchOutOfOrderReplayAndCoherence(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		s := propertyFactStore(rt)
		ctx := context.Background()
		n := rapid.IntRange(2, 8).Draw(rt, "report_count")

		// A random permutation of distinct measurement offsets; arrival order is index order, so arrival
		// and measurement order differ whenever the permutation is not sorted.
		offsets := make([]int, n)
		for i := range offsets {
			offsets[i] = i
		}
		for i := n - 1; i > 0; i-- {
			j := rapid.IntRange(0, i).Draw(rt, "swap")
			offsets[i], offsets[j] = offsets[j], offsets[i]
		}
		base := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
		requests := make([]okrwire.ArtifactIngestRequest, n)
		maxIdx := 0
		for i := 0; i < n; i++ {
			at := base.Add(time.Duration(offsets[i]) * time.Minute)
			requests[i] = factBenchmark(fmt.Sprintf("rapid-%d", i), at, float64(90+offsets[i]))
			if _, err := s.ingestArtifact(ctx, requests[i]); err != nil {
				rt.Fatalf("ingest %d: %v", i, err)
			}
			if offsets[i] > offsets[maxIdx] {
				maxIdx = i
			}
		}

		state := propertyCurrentSeries(rt, s)
		current, err := s.loadCurrentFactSnapshot(ctx, factTestDirection, factTestTenure, factTestCycle, state)
		if err != nil || current == nil {
			rt.Fatalf("current snapshot readback: %+v err=%v", current, err)
		}
		if current.ArtifactID != fmt.Sprintf("rapid-%d", maxIdx) {
			rt.Fatalf("current fact = %q, want latest-measured rapid-%d", current.ArtifactID, maxIdx)
		}

		indexes := factIndexRecords(rt, s)
		if len(indexes) != n {
			rt.Fatalf("index count = %d, want %d", len(indexes), n)
		}
		for _, index := range indexes {
			snapshot := factSnapshotByKey(rt, s, index.FactKey)
			if !containsID(snapshot.ObservationIDs, index.ObservationID) {
				rt.Fatalf("index %q points outside its snapshot %q", index.ObservationID, snapshot.ArtifactID)
			}
		}

		// Replaying every report is answered by the durable receipt and adds no batches or indexes.
		for i := 0; i < n; i++ {
			replayed, err := s.ingestArtifact(ctx, requests[i])
			if err != nil || !replayed.Replayed {
				rt.Fatalf("replay %d = %+v err=%v", i, replayed, err)
			}
		}
		if len(factIndexRecords(rt, s)) != n {
			rt.Fatal("replay duplicated fact indexes")
		}
	})
}
