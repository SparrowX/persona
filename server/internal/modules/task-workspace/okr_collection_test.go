package taskworkspace

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

type collectionFixture struct {
	mu       sync.Mutex
	seat     modapi.WorkspaceDirection
	schedule modapi.OwnedSchedule
	reads    int
}

func (f *collectionFixture) Direction(context.Context, modapi.WorkspaceDirectionID) (modapi.WorkspaceDirection, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.seat, nil
}
func (f *collectionFixture) Inspect(_ context.Context, key string) (modapi.OwnedSchedule, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	if key != f.schedule.OwnerKey {
		return modapi.OwnedSchedule{}, errOKRForbidden
	}
	return f.schedule, nil
}

func collectionStore(t *testing.T, status okrwire.CycleStatus) (*okrStore, *collectionFixture, collectionBinding) {
	t.Helper()
	s := newOKRStore(newMemoryRecords())
	s.now = func() time.Time { return time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC) }
	b := collectionBinding{Direction: "direction", Tenure: "term", Task: "task", Generation: 2}
	f := &collectionFixture{
		seat:     modapi.WorkspaceDirection{ID: "direction", TenureID: modapi.WorkspaceTenureID(b.Tenure)},
		schedule: modapi.OwnedSchedule{TaskID: modapi.OwnedScheduleID(b.Task), OwnerKey: collectionKey(b.Direction, b.Tenure), Generation: b.Generation, Activation: 1, Approved: true},
	}
	s.directions = f
	s.schedules = f
	okrAuthorize(t, s, b.Direction, b.Tenure)
	if _, err := s.saveCycle(t.Context(), okrCycleRequest(b.Direction, b.Tenure, "cycle", status)); err != nil {
		t.Fatal(err)
	}
	return s, f, b
}

func bindForTest(t *testing.T, s *okrStore, f *collectionFixture, b collectionBinding) collectionAdmission {
	t.Helper()
	if err := s.bindCollection(t.Context(), b); err != nil {
		t.Fatal(err)
	}
	f.schedule.Enabled = true
	view, err := s.activeCollectionCycle(t.Context(), b.Direction, b.Tenure)
	if err != nil {
		t.Fatal(err)
	}
	// Match the production authorization path: the owner-approved collector
	// fixes the source contract and population manifest in the binding.
	if err := s.stampCollectionProof(t.Context(), b, view); err != nil {
		t.Fatal(err)
	}
	ticket, err := s.admitCollection(t.Context(), b.Direction, b.Tenure)
	if err != nil {
		t.Fatal(err)
	}
	return ticket
}

func TestCollectionNeverGuessesTenureOrActiveStatus(t *testing.T) {
	ctx := t.Context()
	for _, status := range []okrwire.CycleStatus{okrwire.CycleStatusDraft, okrwire.CycleStatusPaused, okrwire.CycleStatusActive} {
		s, f, b := collectionStore(t, status)
		if _, err := s.admitCollection(ctx, b.Direction, b.Tenure); !errors.Is(err, errOKRForbidden) || f.reads != 0 {
			t.Fatal("unbound direction reached scheduler")
		}
		if err := s.bindCollection(ctx, b); err != nil {
			t.Fatal(err)
		}
		if err := s.bindCollection(ctx, b); err != nil {
			t.Fatal("same reference did not replay", err)
		}
		second := b
		second.Task = "competing"
		f.schedule.TaskID = modapi.OwnedScheduleID(second.Task)
		if err := s.bindCollection(ctx, second); !errors.Is(err, errOKRConflict) {
			t.Fatal("second binding replaced first", err)
		}
		f.schedule.TaskID = modapi.OwnedScheduleID(b.Task)
		f.schedule.Enabled = true
		_, err := s.admitCollection(ctx, b.Direction, b.Tenure)
		if (err == nil) != (status == okrwire.CycleStatusActive) {
			t.Fatalf("status %q, admission error %v", status, err)
		}
		for _, other := range []string{"", "next-term"} {
			f.seat.TenureID = modapi.WorkspaceTenureID(other)
			if _, err := s.admitCollection(ctx, b.Direction, b.Tenure); !errors.Is(err, errOKRForbidden) {
				t.Fatal("reused a historical binding", err)
			}
		}
	}
}

func collectionBenchmark(s *okrStore) okrwire.ArtifactIngestRequest {
	report := benchmarkArtifactRequest("", "", "", "sample", "linux-amd64", s.now(), "primary", 90)
	report.ArtifactID = ""
	return report
}

func TestCollectionRejectsLateResultsAndRouteOverrides(t *testing.T) {
	for name, change := range map[string]func(*collectionFixture){
		"disabled":           func(f *collectionFixture) { f.schedule.Enabled = false },
		"revoked grant":      func(f *collectionFixture) { f.schedule.Approved = false },
		"other task":         func(f *collectionFixture) { f.schedule.TaskID = "replacement" },
		"other owner":        func(f *collectionFixture) { f.schedule.OwnerKey = "other" },
		"changed definition": func(f *collectionFixture) { f.schedule.Generation++ },
		"reloaded":           func(f *collectionFixture) { f.schedule.Activation++ },
		"ended":              func(f *collectionFixture) { f.seat.EndedAt = time.Unix(10, 0) },
		"new tenure":         func(f *collectionFixture) { f.seat.TenureID = "next" },
	} {
		t.Run(name, func(t *testing.T) {
			s, f, b := collectionStore(t, okrwire.CycleStatusActive)
			ticket := bindForTest(t, s, f, b)
			report := collectionBenchmark(s)
			change(f)
			if _, err := s.ingestBoundArtifact(t.Context(), ticket, "occurrence", report); !errors.Is(err, errOKRForbidden) {
				t.Fatalf("late result: %v", err)
			}
			rows, err := s.loadObservations(t.Context(), b.Direction, b.Tenure, "cycle")
			if err != nil || len(rows) != 0 {
				t.Fatalf("late result wrote %d measurements: %v", len(rows), err)
			}
		})
	}
	s, f, b := collectionStore(t, okrwire.CycleStatusActive)
	ticket := bindForTest(t, s, f, b)
	report := collectionBenchmark(s)
	report.DirectionID = "another"
	if _, err := s.ingestBoundArtifact(t.Context(), ticket, "run", report); !errors.Is(err, errOKRForbidden) {
		t.Fatal("producer selected its own direction")
	}
	report.DirectionID = ""
	for _, replay := range []bool{false, true} {
		got, err := s.ingestBoundArtifact(t.Context(), ticket, "run", report)
		if err != nil || got.Replayed != replay {
			t.Fatalf("want replay=%v, got %+v, err=%v", replay, got, err)
		}
	}
	report.Benchmark.P95["primary"] = 80
	if _, err := s.ingestBoundArtifact(t.Context(), ticket, "run", report); !errors.Is(err, errOKRConflict) {
		t.Fatal("conflicting artifact replay", err)
	}
}

// Inject a real competing write after all reads but immediately before the
// atomic compare-and-swap. No sleeps or concurrent goroutines are required.
type beforeLedgerCommit struct {
	modapi.RecordsPort
	once func()
}

func (r *beforeLedgerCommit) Commit(ctx context.Context, b modapi.RecordCommitRequest) (modapi.RecordCommitResult, error) {
	if fn := r.once; fn != nil {
		r.once = nil
		fn()
	}
	return r.RecordsPort.Commit(ctx, b)
}

// Simulate a collector committing immediately after a cycle editor read its
// samples. The editor must not use the newer revision to write an older rollup.
type afterSampleScan struct {
	modapi.RecordsPort
	once func()
}

func (r *afterSampleScan) Scan(ctx context.Context, q modapi.RecordScanQuery) (modapi.RecordScanResult, error) {
	page, err := r.RecordsPort.Scan(ctx, q)
	if fn := r.once; err == nil && string(q.Collection) == okrObservationCollection && fn != nil {
		r.once = nil
		fn()
	}
	return page, err
}

func TestCycleEditCannotOverwriteConcurrentCollection(t *testing.T) {
	ctx := t.Context()
	s, f, b := collectionStore(t, okrwire.CycleStatusActive)
	ticket := bindForTest(t, s, f, b)
	edit := okrCycleRequest(b.Direction, b.Tenure, "cycle", okrwire.CycleStatusActive)
	edit.ExpectedRevision = 1
	edit.Cycle.Title = "Edited while collecting"
	collected := false
	s.records = &afterSampleScan{RecordsPort: s.records, once: func() {
		if _, err := s.ingestBoundArtifact(ctx, ticket, "run", collectionBenchmark(s)); err != nil {
			t.Fatal(err)
		}
		collected = true
	}}
	if _, err := s.saveCycle(ctx, edit); !collected || !errors.Is(err, errOKRConflict) {
		t.Fatalf("collected=%t, edit=%v", collected, err)
	}
	key := okrRollupKey(b.Direction, b.Tenure, "cycle", "primary")
	row, err := s.get(ctx, okrRollupCollection, key)
	if err != nil || row == nil {
		t.Fatal("missing rollup", err)
	}
	state, err := okrDecode[okrwire.SeriesState](row)
	if err != nil || state.Current != 90 {
		t.Fatalf("lost committed measurement: current=%v, err=%v", state.Current, err)
	}
	if _, err := s.saveCycle(ctx, edit); err != nil {
		t.Fatal("edit did not recover on fresh snapshot", err)
	}
}

func TestRevocationAtLedgerCommitLeavesNoMeasurement(t *testing.T) {
	for _, kind := range []string{"bound", "manual", "artifact"} {
		t.Run(kind, func(t *testing.T) {
			ctx := t.Context()
			s, f, b := collectionStore(t, okrwire.CycleStatusActive)
			ticket := bindForTest(t, s, f, b)
			fired := false
			s.records = &beforeLedgerCommit{RecordsPort: s.records, once: func() {
				fired = true
				_, err := s.setControls(ctx, okrwire.ControlsPatch{DirectionID: "direction", TenureID: "term", CollectionAuthorized: okrBool(false)})
				if err != nil {
					t.Fatal(err)
				}
			}}
			var err error
			switch kind {
			case "bound":
				_, err = s.ingestBoundArtifact(ctx, ticket, "run", collectionBenchmark(s))
			case "manual":
				_, err = s.recordObservation(ctx, okrObservationRequest(b.Direction, b.Tenure, "cycle", "sample", pilotCommit(1), 1, 90))
			case "artifact":
				_, err = s.ingestArtifact(ctx, benchmarkArtifactRequest(b.Direction, b.Tenure, "cycle", "sample", "linux-amd64", s.now(), "primary", 90))
			}
			if !fired || !errors.Is(err, errOKRForbidden) {
				t.Fatalf("revocation fired=%t, result=%v", fired, err)
			}
			rows, err := s.loadObservations(ctx, b.Direction, b.Tenure, "cycle")
			if err != nil || len(rows) != 0 {
				t.Fatalf("committed %d measurements on revocation: %v", len(rows), err)
			}
		})
	}
}

// collectionStoreSeries builds an active cycle whose population manifest has
// one primary series per requested id.
func collectionStoreSeries(t *testing.T, status okrwire.CycleStatus, seriesIDs ...string) (*okrStore, *collectionFixture, collectionBinding) {
	t.Helper()
	s := newOKRStore(newMemoryRecords())
	s.now = func() time.Time { return time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC) }
	b := collectionBinding{Direction: "direction", Tenure: "term", Task: "task", Generation: 2}
	f := &collectionFixture{
		seat:     modapi.WorkspaceDirection{ID: "direction", TenureID: modapi.WorkspaceTenureID(b.Tenure)},
		schedule: modapi.OwnedSchedule{TaskID: modapi.OwnedScheduleID(b.Task), OwnerKey: collectionKey(b.Direction, b.Tenure), Generation: b.Generation, Activation: 1, Approved: true},
	}
	s.directions = f
	s.schedules = f
	okrAuthorize(t, s, b.Direction, b.Tenure)
	req := okrCycleRequest(b.Direction, b.Tenure, "cycle", status)
	req.Metrics = make([]okrwire.MetricSpec, 0, len(seriesIDs))
	req.Series = make([]okrwire.MetricSeries, 0, len(seriesIDs))
	for _, id := range seriesIDs {
		metricID := okrwire.MetricID(id + "-metric")
		req.Metrics = append(req.Metrics, okrwire.MetricSpec{
			ID: metricID, Title: id, Unit: "ms", Direction: okr.LowerIsBetter, DefinitionVersion: "v1",
		})
		req.Series = append(req.Series, okrwire.MetricSeries{
			ID: okrwire.SeriesID(id), MetricID: metricID, EnvFingerprint: "linux-amd64", Role: okr.SeriesPrimary,
		})
	}
	if _, err := s.saveCycle(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	return s, f, b
}

// mutateBindingProof rewrites the persisted proof with a test mutation.
func mutateBindingProof(t *testing.T, s *okrStore, b collectionBinding, mutate func(*collectionSourceProof)) {
	t.Helper()
	ctx := t.Context()
	key := collectionKey(b.Direction, b.Tenure)
	record, err := s.get(ctx, okrStateCollection, key)
	if err != nil || record == nil {
		t.Fatalf("binding missing: %v", err)
	}
	current, err := okrDecode[collectionBinding](record)
	if err != nil {
		t.Fatal(err)
	}
	mutate(&current.Proof)
	op, err := okrPut(okrStateCollection, key, revisionOf(record), record.SortKey, current)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.commit(ctx, []modapi.RecordOperation{op}); err != nil {
		t.Fatal(err)
	}
}

func boundBenchmarkPayload(t *testing.T, s *okrStore, b collectionBinding, runID string, series map[okrwire.SeriesID]float64, sourceRef string, at time.Time) []byte {
	t.Helper()
	// The bound consumer path requires empty destination identity; the server
	// fills direction/tenure/cycle from the admission ticket.
	report := benchmarkArtifactRequest("", "", "", "sample", "linux-amd64", at, "primary", 90)
	report.ArtifactID = ""
	report.SourceRef = sourceRef
	report.MeasuredAt = at
	if series != nil {
		report.Benchmark.P95 = series
	}
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func dispatchBoundArtifact(t *testing.T, s *okrStore, b collectionBinding, runID string, payload []byte) error {
	t.Helper()
	return s.DispatchArtifact(t.Context(), modapi.ScheduleOccurrence{
		OwnerKey: collectionKey(b.Direction, b.Tenure),
		TaskID:   modapi.OwnedScheduleID(b.Task),
		RunID:    modapi.ScheduleRunID(runID),
	}, payload)
}

func sourceEvidenceFor(t *testing.T, s *okrStore, b collectionBinding) []collectionSourceEvidence {
	t.Helper()
	ctx := t.Context()
	prefix := okrSourceEvidencePrefix(b.Direction, b.Tenure, "cycle")
	records, err := s.scanAll(ctx, okrStateCollection, modapi.RecordScanSortAsc, prefix, okrPrefixEnd(prefix))
	if err != nil {
		t.Fatal(err)
	}
	evidence := make([]collectionSourceEvidence, 0, len(records))
	for _, record := range records {
		item, err := okrDecode[collectionSourceEvidence](&record)
		if err != nil {
			t.Fatal(err)
		}
		evidence = append(evidence, item)
	}
	return evidence
}

func bindingFromStore(t *testing.T, s *okrStore, b collectionBinding) collectionBinding {
	t.Helper()
	record, err := s.get(t.Context(), okrStateCollection, collectionKey(b.Direction, b.Tenure))
	if err != nil || record == nil {
		t.Fatal("binding missing")
	}
	stored, err := okrDecode[collectionBinding](record)
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

// TestCollectionSourceProofPinnedAtAuthorization verifies the fixed rules,
// dependencies, inputs and population manifest are persisted in the binding
// and that any drift fails the execution gate closed.
func TestCollectionSourceProofPinnedAtAuthorization(t *testing.T) {
	ctx := t.Context()
	s, f, b := collectionStore(t, okrwire.CycleStatusActive)
	bindForTest(t, s, f, b)

	record, err := s.get(ctx, okrStateCollection, collectionKey(b.Direction, b.Tenure))
	if err != nil || record == nil {
		t.Fatal("binding record missing")
	}
	stored, err := okrDecode[collectionBinding](record)
	if err != nil {
		t.Fatal(err)
	}
	proof := stored.Proof
	if proof.Version != collectionSourceProofVersion || proof.ContractDigest == "" || proof.PopulationDigest == "" {
		t.Fatalf("proof not fixed: %+v", proof)
	}
	if proof.CycleID != "cycle" || proof.PopulationCount != 1 || proof.InputVerification != collectionInputDeclaredOnly {
		t.Fatalf("proof content wrong: %+v", proof)
	}
	if !strings.Contains(proof.PopulationJSON, `"series_id":"primary"`) {
		t.Fatalf("manifest missing primary series: %s", proof.PopulationJSON)
	}
	if proof.ContractDigest != okrCanonicalDigest(okrCollectionContract()) {
		t.Fatal("contract digest does not match the reviewed module contract")
	}

	occurrence := modapi.ScheduleOccurrence{
		OwnerKey: collectionKey(b.Direction, b.Tenure),
		TaskID:   modapi.OwnedScheduleID(b.Task),
		RunID:    "run-proof-ok",
	}
	if err := s.DispatchSchedule(ctx, occurrence); err != nil {
		t.Fatalf("valid proof rejected dispatch: %v", err)
	}
	payload := boundBenchmarkPayload(t, s, b, "run-proof-ok", nil, "artifact://benchmark/ok", s.now())
	if err := dispatchBoundArtifact(t, s, b, "run-proof-ok", payload); err != nil {
		t.Fatalf("valid proof rejected artifact: %v", err)
	}

	tamper := map[string]func(*collectionSourceProof){
		"missing proof":        func(p *collectionSourceProof) { *p = collectionSourceProof{} },
		"contract drift":       func(p *collectionSourceProof) { p.ContractDigest = "drift" },
		"population drift":     func(p *collectionSourceProof) { p.PopulationDigest = "drift" },
		"cycle mismatch":       func(p *collectionSourceProof) { p.CycleID = "other-cycle" },
		"verification widened": func(p *collectionSourceProof) { p.InputVerification = "verified_complete" },
	}
	for name, mutate := range tamper {
		t.Run(name, func(t *testing.T) {
			s, f, b := collectionStore(t, okrwire.CycleStatusActive)
			bindForTest(t, s, f, b)
			mutateBindingProof(t, s, b, mutate)
			occ := modapi.ScheduleOccurrence{
				OwnerKey: collectionKey(b.Direction, b.Tenure),
				TaskID:   modapi.OwnedScheduleID(b.Task),
				RunID:    "run-tamper",
			}
			if err := s.DispatchSchedule(t.Context(), occ); !errors.Is(err, modapi.ErrScheduleNotEligible) {
				t.Fatalf("dispatch accepted drifted proof: %v", err)
			}
			payload := boundBenchmarkPayload(t, s, b, "run-tamper", nil, "artifact://benchmark/tamper", s.now())
			if err := dispatchBoundArtifact(t, s, b, "run-tamper", payload); !errors.Is(err, errOKRForbidden) {
				t.Fatalf("artifact accepted drifted proof: %v", err)
			}
			rows, err := s.loadObservations(t.Context(), b.Direction, b.Tenure, "cycle")
			if err != nil || len(rows) != 0 {
				t.Fatalf("drifted proof wrote %d observations: %v", len(rows), err)
			}
			if evidence := sourceEvidenceFor(t, s, b); len(evidence) != 0 {
				t.Fatalf("drifted proof wrote %d evidence records", len(evidence))
			}
			view := readBindingView(t, s, b)
			if view == nil || view.State != okrwire.BindingLive || view.ManualAllowed || !view.NextRunAt.IsZero() {
				t.Fatalf("board must keep reauthorization entry without execution timing: %+v", view)
			}
		})
	}
}

// TestSourceEvidenceTracksInputChanges proves the production consumer path
// retains each run's input evidence and that changed inputs produce changed
// measured observations while the source boundary stays declared-only.
func TestSourceEvidenceTracksInputChanges(t *testing.T) {
	ctx := t.Context()
	s, f, b := collectionStore(t, okrwire.CycleStatusActive)
	bindForTest(t, s, f, b)

	firstAt := s.now()
	secondAt := firstAt.Add(time.Minute)
	first := boundBenchmarkPayload(t, s, b, "run-1", nil, "artifact://benchmark/commit-a", firstAt)
	if err := dispatchBoundArtifact(t, s, b, "run-1", first); err != nil {
		t.Fatal(err)
	}
	values := map[okrwire.SeriesID]float64{"primary": 95}
	second := boundBenchmarkPayload(t, s, b, "run-2", values, "artifact://benchmark/commit-b", secondAt)
	if err := dispatchBoundArtifact(t, s, b, "run-2", second); err != nil {
		t.Fatal(err)
	}

	evidence := sourceEvidenceFor(t, s, b)
	if len(evidence) != 2 {
		t.Fatalf("evidence records = %d, want 2", len(evidence))
	}
	if evidence[0].SourceRef != "artifact://benchmark/commit-a" || evidence[1].SourceRef != "artifact://benchmark/commit-b" {
		t.Fatalf("source refs not retained in order: %+v", evidence)
	}
	if evidence[0].ContractDigest == "" || evidence[0].PopulationDigest == "" ||
		evidence[0].InputVerification != collectionInputDeclaredOnly {
		t.Fatalf("evidence missing proof linkage: %+v", evidence[0])
	}

	observations, err := s.loadObservations(ctx, b.Direction, b.Tenure, "cycle")
	if err != nil || len(observations) != 2 {
		t.Fatalf("observations = %d, err=%v", len(observations), err)
	}
	refs := map[string]bool{}
	for _, observation := range observations {
		refs[observation.ArtifactRef] = true
	}
	if !refs["artifact://benchmark/commit-a"] || !refs["artifact://benchmark/commit-b"] {
		t.Fatalf("observations do not carry both input refs: %+v", refs)
	}

	coverage, err := s.collectionCoverage(ctx, bindingFromStore(t, s, b), "cycle")
	if err != nil {
		t.Fatal(err)
	}
	if coverage.Status != collectionCoverageComplete || coverage.MeasuredSeries != 1 ||
		coverage.PopulationTotal != 1 || coverage.EvidenceCount != 2 {
		t.Fatalf("coverage = %+v, want complete 1/1 with 2 evidence", coverage)
	}
	if coverage.InputsComplete || coverage.InputVerification != collectionInputDeclaredOnly {
		t.Fatalf("hub must not claim node inputs complete: %+v", coverage)
	}

	key := okrRollupKey(b.Direction, b.Tenure, "cycle", "primary")
	record, err := s.get(ctx, okrRollupCollection, key)
	if err != nil || record == nil {
		t.Fatal("rollup missing")
	}
	state, err := okrDecode[okrwire.SeriesState](record)
	if err != nil {
		t.Fatal(err)
	}
	if state.Current != 95 {
		t.Fatalf("rollup current = %v, want 95 from changed input", state.Current)
	}
}

// TestCoverageMarksPartialPopulation explicitly proves an unmeasured series
// is listed as missing and never folded into a complete claim.
func TestCoverageMarksPartialPopulation(t *testing.T) {
	ctx := t.Context()
	s, f, b := collectionStoreSeries(t, okrwire.CycleStatusActive, "primary", "secondary", "tertiary")
	bindForTest(t, s, f, b)

	one := map[okrwire.SeriesID]float64{"primary": 90}
	payload := boundBenchmarkPayload(t, s, b, "run-partial", one, "artifact://benchmark/partial", s.now())
	if err := dispatchBoundArtifact(t, s, b, "run-partial", payload); err != nil {
		t.Fatal(err)
	}
	coverage, err := s.collectionCoverage(ctx, bindingFromStore(t, s, b), "cycle")
	if err != nil {
		t.Fatal(err)
	}
	if coverage.Status != collectionCoveragePartial || coverage.PopulationTotal != 3 || coverage.MeasuredSeries != 1 {
		t.Fatalf("coverage = %+v, want partial 1/3", coverage)
	}
	if len(coverage.MissingSeries) != 2 {
		t.Fatalf("missing = %v, want secondary/tertiary", coverage.MissingSeries)
	}
	if coverage.InputsComplete {
		t.Fatal("partial population must not claim input completeness")
	}

	two := map[okrwire.SeriesID]float64{"secondary": 80, "tertiary": 70}
	payload = boundBenchmarkPayload(t, s, b, "run-rest", two, "artifact://benchmark/rest", s.now().Add(time.Minute))
	if err := dispatchBoundArtifact(t, s, b, "run-rest", payload); err != nil {
		t.Fatal(err)
	}
	coverage, err = s.collectionCoverage(ctx, bindingFromStore(t, s, b), "cycle")
	if err != nil {
		t.Fatal(err)
	}
	if coverage.Status != collectionCoverageComplete || coverage.MeasuredSeries != 3 || len(coverage.MissingSeries) != 0 {
		t.Fatalf("coverage after rest = %+v", coverage)
	}
	// Even full population coverage never verifies node-side input reads.
	if coverage.InputsComplete || coverage.InputVerification != collectionInputDeclaredOnly {
		t.Fatalf("source boundary must stay declared-only: %+v", coverage)
	}
}

// TestCoverageExcludesEvidenceFromPreviousProof proves that after the
// population manifest changes and the owner re-authorizes, runs committed
// under the previous proof cannot satisfy the new manifest, and evidence for
// series outside the current population never inflates the measured count.
func TestCoverageExcludesEvidenceFromPreviousProof(t *testing.T) {
	ctx := t.Context()
	s, f, b := collectionStoreSeries(t, okrwire.CycleStatusActive, "primary")
	bindForTest(t, s, f, b)

	first := map[okrwire.SeriesID]float64{"primary": 90}
	payload := boundBenchmarkPayload(t, s, b, "run-old", first, "artifact://benchmark/old", s.now())
	if err := dispatchBoundArtifact(t, s, b, "run-old", payload); err != nil {
		t.Fatal(err)
	}
	oldProof := bindingFromStore(t, s, b).Proof
	oldEvidence := sourceEvidenceFor(t, s, b)
	if len(oldEvidence) != 1 ||
		oldEvidence[0].ContractDigest != oldProof.ContractDigest ||
		oldEvidence[0].PopulationDigest != oldProof.PopulationDigest {
		t.Fatalf("old evidence must retain its commit-time proof: %+v", oldEvidence)
	}
	coverage, err := s.collectionCoverage(ctx, bindingFromStore(t, s, b), "cycle")
	if err != nil || coverage.Status != collectionCoverageComplete || coverage.MeasuredSeries != 1 {
		t.Fatalf("initial coverage = %+v err=%v", coverage, err)
	}

	// Change the population definition (add a series) and re-authorize, exactly
	// as a lead redefining the cycle followed by owner approval would.
	view, err := s.activeCollectionCycle(ctx, b.Direction, b.Tenure)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	edit := okrwire.CycleSaveRequest{
		DirectionID:      okrwire.DirectionID(b.Direction),
		TenureID:         okrwire.TenureID(b.Tenure),
		ExpectedRevision: view.snapshot.Revision,
		Cycle: okrwire.Cycle{
			ID: okrwire.CycleID("cycle"), Title: "Wave cycle", Status: okrwire.CycleStatusActive,
			Phase:       okr.CyclePhaseTracking,
			PeriodStart: start, PeriodEnd: start.Add(7 * 24 * time.Hour),
		},
		Metrics: []okrwire.MetricSpec{
			{ID: "primary-metric", Title: "primary", Unit: "ms", Direction: okr.LowerIsBetter, DefinitionVersion: "v1"},
			{ID: "secondary-metric", Title: "secondary", Unit: "ms", Direction: okr.LowerIsBetter, DefinitionVersion: "v1"},
		},
		Series: []okrwire.MetricSeries{
			{ID: "primary", MetricID: "primary-metric", EnvFingerprint: "linux-amd64", Role: okr.SeriesPrimary},
			{ID: "secondary", MetricID: "secondary-metric", EnvFingerprint: "linux-amd64", Role: okr.SeriesPrimary},
		},
	}
	if _, err := s.saveCycle(ctx, edit); err != nil {
		t.Fatalf("extend cycle population: %v", err)
	}
	rebound, err := s.activeCollectionCycle(ctx, b.Direction, b.Tenure)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.stampCollectionProof(ctx, bindingFromStore(t, s, b), rebound); err != nil {
		t.Fatalf("re-stamp proof: %v", err)
	}
	current := bindingFromStore(t, s, b)
	if current.Proof.PopulationCount != 2 || current.Proof.PopulationDigest == "" {
		t.Fatalf("proof not re-anchored to new population: %+v", current.Proof)
	}

	coverage, err = s.collectionCoverage(ctx, current, "cycle")
	if err != nil {
		t.Fatal(err)
	}
	if coverage.Status != collectionCoverageUnverified || coverage.EvidenceCount != 0 {
		t.Fatalf("old evidence must not count for the new proof: %+v", coverage)
	}
	if coverage.PopulationTotal != 2 || coverage.MeasuredSeries != 0 {
		t.Fatalf("coverage = %+v, want 0 measured of 2", coverage)
	}
	if len(coverage.MissingSeries) != 2 {
		t.Fatalf("missing = %v, want both series; old run was under a prior manifest", coverage.MissingSeries)
	}

	// Replaying the old receipt under the current proof must return the deduped
	// result without backfilling or re-stamping its immutable source evidence.
	currentTicket, err := s.admitCollection(ctx, b.Direction, b.Tenure)
	if err != nil {
		t.Fatal(err)
	}
	var oldReport okrwire.ArtifactIngestRequest
	if err := json.Unmarshal(payload, &oldReport); err != nil {
		t.Fatal(err)
	}
	replayed, err := s.ingestBoundArtifact(ctx, currentTicket, "run-old", oldReport)
	if err != nil || !replayed.Replayed {
		t.Fatalf("old receipt replay = %+v, err=%v", replayed, err)
	}
	evidenceAfterReplay := sourceEvidenceFor(t, s, b)
	if len(evidenceAfterReplay) != 1 ||
		evidenceAfterReplay[0].ContractDigest != oldProof.ContractDigest ||
		evidenceAfterReplay[0].PopulationDigest != oldProof.PopulationDigest {
		t.Fatalf("replay altered old proof evidence: %+v", evidenceAfterReplay)
	}

	// A new run under the current proof measures both series; only its evidence
	// is counted, even though the old record remains in the store.
	second := map[okrwire.SeriesID]float64{"primary": 91, "secondary": 80}
	payload = boundBenchmarkPayload(t, s, b, "run-new", second, "artifact://benchmark/new", s.now().Add(time.Minute))
	if err := dispatchBoundArtifact(t, s, b, "run-new", payload); err != nil {
		t.Fatal(err)
	}
	coverage, err = s.collectionCoverage(ctx, bindingFromStore(t, s, b), "cycle")
	if err != nil {
		t.Fatal(err)
	}
	if coverage.Status != collectionCoverageComplete || coverage.MeasuredSeries != 2 || coverage.EvidenceCount != 1 {
		t.Fatalf("coverage after re-run = %+v", coverage)
	}

	// Defensive bound: evidence carrying a series outside the manifest (and the
	// current digests) must never push MeasuredSeries past PopulationTotal.
	ticket, err := s.admitCollection(ctx, b.Direction, b.Tenure)
	if err != nil {
		t.Fatal(err)
	}
	foreign := okrwire.ArtifactIngestResult{
		ArtifactID: "bound-foreign-series",
		Results: []okrwire.ObservationWriteResult{
			{SeriesID: "primary"},
			{SeriesID: "not-in-manifest"},
		},
	}
	foreignEvidence := newCollectionSourceEvidence(
		ticket, "occ-foreign", collectionBenchmark(s), foreign, s.now().UTC(),
	)
	foreignOp, err := collectionSourceEvidenceOperation(foreignEvidence)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.commit(ctx, []modapi.RecordOperation{foreignOp}); err != nil {
		t.Fatal(err)
	}
	coverage, err = s.collectionCoverage(ctx, bindingFromStore(t, s, b), "cycle")
	if err != nil {
		t.Fatal(err)
	}
	if coverage.MeasuredSeries > coverage.PopulationTotal {
		t.Fatalf("measured %d exceeds population %d: %+v", coverage.MeasuredSeries, coverage.PopulationTotal, coverage)
	}
	if coverage.MeasuredSeries != 2 || coverage.Status != collectionCoverageComplete {
		t.Fatalf("out-of-population series leaked into coverage: %+v", coverage)
	}
}

// TestRapidAdmissionGateProperty generates authority drift and proves the
// slot consumer only admits the fully live, proof-bound tenure, with no write.
func TestRapidAdmissionGateProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ctx := t.Context()
		s, f, b := collectionStore(t, okrwire.CycleStatusActive)
		records := &countingRecords{RecordsPort: s.records}
		s.records = records
		bindForTest(t, s, f, b)

		mutate := rapid.IntRange(0, 11).Draw(rt, "mutation")
		switch mutate {
		case 0:
			_, err := s.setControls(ctx, okrwire.ControlsPatch{
				DirectionID: okrwire.DirectionID(b.Direction), TenureID: okrwire.TenureID(b.Tenure),
				CollectionAuthorized: okrBool(false),
			})
			if err != nil {
				t.Fatal(err)
			}
		case 1:
			f.seat.EndedAt = time.Unix(10, 0)
		case 2:
			f.seat.TenureID = modapi.WorkspaceTenureID("next-term")
		case 3:
			f.schedule.Enabled = false
		case 4:
			f.schedule.Approved = false
		case 5:
			f.schedule.Generation++
		case 6:
			f.schedule.OwnerKey = "other-owner"
		case 7:
			f.schedule.TaskID = modapi.OwnedScheduleID("replacement")
		case 8:
			mutateBindingProof(t, s, b, func(p *collectionSourceProof) { p.ContractDigest = "drift" })
		case 9:
			mutateBindingProof(t, s, b, func(p *collectionSourceProof) { p.PopulationDigest = "drift" })
		case 10:
			mutateBindingProof(t, s, b, func(p *collectionSourceProof) { p.CycleID = "gone" })
		case 11:
			s.schedules = nil // module slot withdrawn / hot unload
		}
		records.commits = 0
		occurrence := modapi.ScheduleOccurrence{
			OwnerKey: collectionKey(b.Direction, b.Tenure),
			TaskID:   modapi.OwnedScheduleID(b.Task),
			RunID:    "run-property",
		}
		err := s.DispatchSchedule(ctx, occurrence)
		if !errors.Is(err, modapi.ErrScheduleNotEligible) {
			t.Fatalf("mutation %d accepted dispatch: %v", mutate, err)
		}
		if records.commits != 0 {
			t.Fatalf("ineligible dispatch committed %d batches", records.commits)
		}
		rows, loadErr := s.loadObservations(ctx, b.Direction, b.Tenure, "cycle")
		if loadErr != nil || len(rows) != 0 {
			t.Fatalf("ineligible dispatch wrote observations: %d err=%v", len(rows), loadErr)
		}
	})
}

// TestRapidReplayNeverBooksTwiceProperty proves duplicate occurrence delivery
// is idempotent while a different payload under the same identity conflicts.
func TestRapidReplayNeverBooksTwiceProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ctx := t.Context()
		s, f, b := collectionStore(t, okrwire.CycleStatusActive)
		bindForTest(t, s, f, b)
		value := rapid.Float64Range(1, 1000).Draw(rt, "value")
		runID := "run-" + rapid.StringMatching("[a-z0-9]{12}").Draw(rt, "runID")
		payload := boundBenchmarkPayload(t, s, b, runID,
			map[okrwire.SeriesID]float64{"primary": value}, "artifact://benchmark/property", s.now())
		if err := dispatchBoundArtifact(t, s, b, runID, payload); err != nil {
			t.Fatal(err)
		}
		if err := dispatchBoundArtifact(t, s, b, runID, payload); err != nil {
			t.Fatalf("replay rejected: %v", err)
		}
		rows, err := s.loadObservations(ctx, b.Direction, b.Tenure, "cycle")
		if err != nil || len(rows) != 1 {
			t.Fatalf("replay booked %d observations: %v", len(rows), err)
		}
		if len(sourceEvidenceFor(t, s, b)) != 1 {
			t.Fatal("replay created duplicate source evidence")
		}
		changed := boundBenchmarkPayload(t, s, b, runID,
			map[okrwire.SeriesID]float64{"primary": value + 1}, "artifact://benchmark/property", s.now())
		if err := dispatchBoundArtifact(t, s, b, runID, changed); !errors.Is(err, errOKRConflict) {
			t.Fatalf("different payload on same occurrence: %v", err)
		}
	})
}

// TestRapidConcurrentEvidenceCommitProperty proves concurrent redeliveries
// commit one receipt/observation/evidence batch and never rewrite evidence
// after the binding proof is invalidated. Synchronization is the goroutine
// barrier itself; no fixed sleep is involved.
func TestRapidConcurrentEvidenceCommitProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ctx := t.Context()
		s, f, b := collectionStoreSeries(t, okrwire.CycleStatusActive, "primary")
		ticket := bindForTest(t, s, f, b)
		value := rapid.Float64Range(1, 1000).Draw(rt, "value")
		runID := "run-" + rapid.StringMatching("[a-z0-9]{12}").Draw(rt, "runID")
		payload := boundBenchmarkPayload(t, s, b, runID,
			map[okrwire.SeriesID]float64{"primary": value}, "artifact://benchmark/concurrent", s.now())
		var report okrwire.ArtifactIngestRequest
		if err := json.Unmarshal(payload, &report); err != nil {
			t.Fatal(err)
		}

		workers := rapid.IntRange(2, 8).Draw(rt, "workers")
		var wg sync.WaitGroup
		errs := make(chan error, workers)
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := s.ingestBoundArtifact(context.Background(), ticket, runID, report)
				errs <- err
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("concurrent bound ingest failed: %v", err)
			}
		}

		rows, err := s.loadObservations(ctx, b.Direction, b.Tenure, "cycle")
		if err != nil || len(rows) != 1 {
			t.Fatalf("concurrent commit booked %d observations: %v", len(rows), err)
		}
		evidence := sourceEvidenceFor(t, s, b)
		if len(evidence) != 1 {
			t.Fatalf("concurrent commit wrote %d evidence records", len(evidence))
		}
		proof := bindingFromStore(t, s, b).Proof
		if evidence[0].ContractDigest != proof.ContractDigest ||
			evidence[0].PopulationDigest != proof.PopulationDigest {
			t.Fatalf("evidence proof = %+v, binding proof = %+v", evidence[0], proof)
		}

		replayed, err := s.ingestBoundArtifact(ctx, ticket, runID, report)
		if err != nil || !replayed.Replayed {
			t.Fatalf("sequential replay = %+v, err=%v", replayed, err)
		}
		if len(sourceEvidenceFor(t, s, b)) != 1 {
			t.Fatal("receipt replay duplicated evidence")
		}

		mutation := rapid.IntRange(0, 3).Draw(rt, "proofMutation")
		mutateBindingProof(t, s, b, func(p *collectionSourceProof) {
			switch mutation {
			case 0:
				*p = collectionSourceProof{}
			case 1:
				p.ContractDigest = "drift"
			case 2:
				p.PopulationDigest = "drift"
			default:
				p.CycleID = "gone"
			}
		})
		if err := dispatchBoundArtifact(t, s, b, runID, payload); !errors.Is(err, errOKRForbidden) {
			t.Fatalf("proof mutation %d accepted artifact: %v", mutation, err)
		}
		if rows, err := s.loadObservations(ctx, b.Direction, b.Tenure, "cycle"); err != nil || len(rows) != 1 {
			t.Fatalf("proof mutation wrote observations: %d err=%v", len(rows), err)
		}
		evidence = sourceEvidenceFor(t, s, b)
		if len(evidence) != 1 ||
			evidence[0].ContractDigest != proof.ContractDigest ||
			evidence[0].PopulationDigest != proof.PopulationDigest {
			t.Fatalf("proof mutation changed evidence: %+v", evidence)
		}
	})
}

// TestRapidUnknownRunNeverReexecutesProperty covers unknown outcomes, busy
// coalescing, revoked eligibility and generic failures across random classes.
func TestRapidUnknownRunNeverReexecutesProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ctx := t.Context()
		s, port, b := manualFixture(t)
		kind := rapid.IntRange(0, 3).Draw(rt, "kind")
		switch kind {
		case 0:
			port.runUnknown = true
			// The node result is indeterminate; the production classifier
			// recognizes the unknown outcome from the acknowledgement error.
			port.runErr = errors.New("node outcome unknown: acknowledgement lost")
		case 1:
			port.busy = true
		case 2:
			port.runErr = modapi.ErrScheduleNotEligible
		case 3:
			port.runErr = errors.New("scheduled script exited with code 7")
		}
		requestID := "req-" + rapid.StringMatching("[a-z0-9]{10}").Draw(rt, "requestID")
		first, err := s.runCollection(ctx, b.Direction, b.Tenure, requestID)
		if err != nil {
			t.Fatalf("first run returned error: %v", err)
		}
		wantState := map[int]string{
			0: modapi.ManualStateUnknown,
			1: modapi.ManualStateFailed,
			2: modapi.ManualStateFailed,
			3: modapi.ManualStateFailed,
		}[kind]
		if first.State != wantState {
			t.Fatalf("kind %d state = %q, want %q (%+v)", kind, first.State, wantState, first)
		}
		callsAfterFirst := len(port.runCalls)
		second, err := s.runCollection(ctx, b.Direction, b.Tenure, requestID)
		if err != nil {
			t.Fatalf("replay of terminal request errored: %v", err)
		}
		if second.State != wantState {
			t.Fatalf("replay state = %q, want %q", second.State, wantState)
		}
		if len(port.runCalls) != callsAfterFirst {
			t.Fatalf("terminal request executed again: calls %d -> %d", callsAfterFirst, len(port.runCalls))
		}
		rows, err := s.loadObservations(ctx, b.Direction, b.Tenure, "cycle")
		if err != nil || len(rows) != 0 {
			t.Fatalf("failed/unknown run wrote %d observations: %v", len(rows), err)
		}
	})
}
