package taskworkspace

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

const (
	factTestDirection = "dir-fact"
	factTestTenure    = "tenure-fact"
	factTestCycle     = "cycle-fact"
)

// factTestStore builds an active cycle with the default latency metric/primary series and collection
// authorization, using the in-memory record engine.
func factTestStore(t *testing.T) (*okrStore, *memoryRecords) {
	t.Helper()
	records := newMemoryRecords()
	s := newOKRStore(records)
	s.now = func() time.Time { return time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC) }
	okrAuthorize(t, s, factTestDirection, factTestTenure)
	if _, err := s.saveCycle(t.Context(), okrCycleRequest(factTestDirection, factTestTenure, factTestCycle, okrwire.CycleStatusActive)); err != nil {
		t.Fatal(err)
	}
	return s, records
}

func factBenchmark(artifact string, at time.Time, value float64) okrwire.ArtifactIngestRequest {
	return benchmarkArtifactRequest(factTestDirection, factTestTenure, factTestCycle, artifact,
		"linux-amd64", at, "primary", value)
}

// batchRecorder wraps the memory engine and records every commit request for atomicity assertions.
type batchRecorder struct {
	*memoryRecords
	mu       sync.Mutex
	requests []modapi.RecordCommitRequest
	before   func(modapi.RecordCommitRequest) error
}

func (r *batchRecorder) Commit(ctx context.Context, req modapi.RecordCommitRequest) (modapi.RecordCommitResult, error) {
	if r.before != nil {
		if err := r.before(req); err != nil {
			return modapi.RecordCommitResult{}, err
		}
	}
	r.mu.Lock()
	r.requests = append(r.requests, req)
	r.mu.Unlock()
	return r.memoryRecords.Commit(ctx, req)
}

func (r *batchRecorder) snapshotRequests() []modapi.RecordCommitRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]modapi.RecordCommitRequest, len(r.requests))
	copy(out, r.requests)
	return out
}

// okrTB is the small fatal/helper surface shared by *testing.T and *rapid.T.
type okrTB interface {
	Helper()
	Fatal(args ...any)
	Fatalf(format string, args ...any)
	Context() context.Context
}

func factIndexRecords(tb okrTB, s *okrStore) []okrFactIndex {
	tb.Helper()
	records, err := s.scanAll(tb.Context(), okrEvidenceCollection, modapi.RecordScanSortAsc,
		okrFactIndexPrefix(factTestDirection, factTestTenure, factTestCycle),
		okrPrefixEnd(okrFactIndexPrefix(factTestDirection, factTestTenure, factTestCycle)))
	if err != nil {
		tb.Fatal(err)
	}
	indexes := make([]okrFactIndex, 0, len(records))
	for i := range records {
		index, err := okrDecode[okrFactIndex](&records[i])
		if err != nil {
			tb.Fatal(err)
		}
		indexes = append(indexes, index)
	}
	return indexes
}

func factSnapshotByKey(tb okrTB, s *okrStore, key string) *okrFactSnapshot {
	tb.Helper()
	record, err := s.get(tb.Context(), okrEvidenceCollection, key)
	if err != nil {
		tb.Fatal(err)
	}
	if record == nil {
		tb.Fatalf("fact snapshot %q missing", key)
	}
	snapshot, err := okrDecode[okrFactSnapshot](record)
	if err != nil {
		tb.Fatal(err)
	}
	return &snapshot
}

// TestFactSnapshotCommittedAtomicallyAndReadViaCurrentObservation proves one commit carries the snapshot,
// its batch index, the observations, rollups and durable receipt, and that the read path resolves the snapshot
// through the reconciled CurrentObservationID rather than a latest-facts scan.
func TestFactSnapshotCommittedAtomicallyAndReadViaCurrentObservation(t *testing.T) {
	s, records := factTestStore(t)
	recorder := &batchRecorder{memoryRecords: records}
	s.records = recorder

	at := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	req := factBenchmark("artifact-1", at, 95)
	result, err := s.ingestArtifact(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Results) != 1 {
		t.Fatalf("results = %d, want 1", len(result.Results))
	}

	requests := recorder.snapshotRequests()
	if len(requests) != 1 {
		t.Fatalf("commit calls = %d, want exactly one atomic batch", len(requests))
	}
	collections := map[modapi.RecordCollection]bool{}
	for _, op := range requests[0].Ops {
		collections[op.Collection] = true
	}
	for _, want := range []modapi.RecordCollection{
		okrStateCollection, okrObservationCollection, okrEvidenceCollection, okrRollupCollection,
	} {
		if !collections[modapi.RecordCollection(want)] {
			t.Fatalf("atomic batch missing collection %q: %+v", want, collections)
		}
	}

	indexes := factIndexRecords(t, s)
	if len(indexes) != 1 {
		t.Fatalf("fact indexes = %d, want 1", len(indexes))
	}
	snapshot := factSnapshotByKey(t, s, indexes[0].FactKey)
	if snapshot.ArtifactID != "artifact-1" || snapshot.Digest == "" || len(snapshot.ObservationIDs) != 1 {
		t.Fatalf("snapshot = %+v", snapshot)
	}

	board := boardSeries(t, s, factTestDirection, factTestTenure, "latency", "primary")
	if board.CurrentObservationID == "" {
		t.Fatal("reconciliation has no current observation id")
	}
	resolved, err := s.loadCurrentFactSnapshot(t.Context(), factTestDirection, factTestTenure, factTestCycle, board)
	if err != nil {
		t.Fatal(err)
	}
	if resolved == nil || resolved.ArtifactID != "artifact-1" {
		t.Fatalf("readback snapshot = %+v, want artifact-1", resolved)
	}
	if resolved.ObservationIDs[0] != board.CurrentObservationID {
		t.Fatalf("snapshot observation %v does not match current %q", resolved.ObservationIDs, board.CurrentObservationID)
	}
}

// TestFactReadbackIsIndependentOfArrivalOrder inserts reports out of measurement order and proves the current
// observation always resolves to its own same-batch snapshot, never the last-arrived fact record.
func TestFactReadbackIsIndependentOfArrivalOrder(t *testing.T) {
	s, _ := factTestStore(t)
	ctx := t.Context()
	base := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)
	// Arrival order differs from measurement order: A(t1) -> C(t2, late) -> B(t3).
	reports := []struct {
		id    string
		at    time.Time
		value float64
	}{
		{"a", base.Add(1 * time.Hour), 100},
		{"c", base.Add(2 * time.Hour), 95},
		{"b", base.Add(3 * time.Hour), 90},
	}
	for _, report := range reports {
		if _, err := s.ingestArtifact(ctx, factBenchmark(report.id, report.at, report.value)); err != nil {
			t.Fatalf("ingest %s: %v", report.id, err)
		}
	}

	board := boardSeries(t, s, factTestDirection, factTestTenure, "latency", "primary")
	if board.CurrentObservationID == "" {
		t.Fatal("no current observation")
	}
	current, err := s.loadCurrentFactSnapshot(ctx, factTestDirection, factTestTenure, factTestCycle, board)
	if err != nil {
		t.Fatal(err)
	}
	if current == nil || current.ArtifactID != "b" {
		t.Fatalf("current fact = %+v, want b (latest measured, not last arrived c)", current)
	}

	// Every batch reference must resolve to its own coherent snapshot.
	for _, index := range factIndexRecords(t, s) {
		snapshot := factSnapshotByKey(t, s, index.FactKey)
		if snapshot.ArtifactID == "" {
			t.Fatalf("empty snapshot for index %+v", index)
		}
		found := false
		for _, id := range snapshot.ObservationIDs {
			if id == index.ObservationID {
				found = true
			}
		}
		if !found {
			t.Fatalf("index observation %q absent from its snapshot %q", index.ObservationID, snapshot.ArtifactID)
		}
	}

	// A later arrival carrying an older measurement must not move the authoritative current pointer.
	if _, err := s.ingestArtifact(ctx, factBenchmark("d-late", base.Add(30*time.Minute), 101)); err != nil {
		t.Fatal(err)
	}
	board = boardSeries(t, s, factTestDirection, factTestTenure, "latency", "primary")
	current, err = s.loadCurrentFactSnapshot(ctx, factTestDirection, factTestTenure, factTestCycle, board)
	if err != nil {
		t.Fatal(err)
	}
	if current == nil || current.ArtifactID != "b" {
		t.Fatalf("late older report changed current fact to %+v", current)
	}
}

// TestFactReplayIsIdempotentAndDifferentPayloadConflicts covers the durable business receipt.
func TestFactReplayIsIdempotentAndDifferentPayloadConflicts(t *testing.T) {
	s, _ := factTestStore(t)
	ctx := t.Context()
	at := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	first := factBenchmark("replay-1", at, 95)
	if _, err := s.ingestArtifact(ctx, first); err != nil {
		t.Fatal(err)
	}
	again, err := s.ingestArtifact(ctx, first)
	if err != nil || !again.Replayed {
		t.Fatalf("replay = %+v err=%v, want replayed", again, err)
	}
	if len(factIndexRecords(t, s)) != 1 {
		t.Fatal("replay duplicated the fact batch")
	}

	// Same idempotency key with different content is a conflict, not a second batch.
	different := first
	different.ArtifactID = "replay-other"
	different.IdempotencyKey = string(first.ArtifactID)
	different.Benchmark.P95["primary"] = 120
	if _, err := s.ingestArtifact(ctx, different); !errors.Is(err, errOKRConflict) {
		t.Fatalf("same-key different payload err = %v, want conflict", err)
	}
	if len(factIndexRecords(t, s)) != 1 {
		t.Fatal("conflicting reuse created a fact batch")
	}
}

// TestFactOverLimitReportsFailClosed checks the bounded measurement and row limits.
func TestFactOverLimitReportsFailClosed(t *testing.T) {
	s, _ := factTestStore(t)
	ctx := t.Context()
	at := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

	tooMany := codeArtifactRequest(factTestDirection, factTestTenure, factTestCycle, "too-many", at, 1, 1)
	tooMany.CodeScale.Values = map[okrwire.SeriesID]float64{}
	for i := 0; i < okrArtifactMaxMeasurements+1; i++ {
		tooMany.CodeScale.Values[okrwire.SeriesID(fmt.Sprintf("series-%02d", i))] = float64(i)
	}
	if _, err := s.ingestArtifact(ctx, tooMany); !errors.Is(err, errOKRInvalid) {
		t.Fatalf("17 measurements err = %v, want invalid", err)
	}

	// Structured rows are capped before any reduction work.
	provider := &fakeFactContracts{spec: countLatencySpec("latency-v1")}
	s.directions = provider
	rows := make([]okrwire.FactRow, okrFactMaxRows+1)
	for i := range rows {
		rows[i] = okrwire.FactRow{Values: map[okrwire.FactColumnID]okrwire.FactValue{
			"target": {Kind: okrwire.FactValueID, ID: okrwire.FactCellID(fmt.Sprintf("row-%03d", i))},
		}}
	}
	tooManyRows := okrwire.ArtifactIngestRequest{
		DirectionID: okrwire.DirectionID(factTestDirection), TenureID: okrwire.TenureID(factTestTenure),
		CycleID: okrwire.CycleID(factTestCycle), ArtifactID: "too-many-rows", SourceRef: "test",
		Kind: okrwire.ArtifactStructuredReport, MeasuredAt: at,
		Structured: &okrwire.StructuredReport{
			SchemaVersion: "latency-v1", Rows: rows,
			Provenance: okrwire.FactProvenance{Kind: okrwire.FactProvenanceScriptMeasured, ScriptID: "script", ApprovalID: "approval"},
		},
	}
	if _, err := s.ingestArtifact(ctx, tooManyRows); !errors.Is(err, errOKRInvalid) {
		t.Fatalf("%d rows err = %v, want invalid", okrFactMaxRows+1, err)
	}
}

// TestFactCommitFailureLeavesNoPartialBatch injects a storage failure before the atomic publish and asserts
// that no fact, index, observation, rollup or receipt becomes visible.
func TestFactCommitFailureLeavesNoPartialBatch(t *testing.T) {
	s, records := factTestStore(t)
	recorder := &batchRecorder{memoryRecords: records}
	recorder.before = func(modapi.RecordCommitRequest) error { return modapi.ErrRecordUnavailable }
	s.records = recorder

	if _, err := s.ingestArtifact(t.Context(), factBenchmark("failed-1", time.Now(), 90)); !errors.Is(err, errOKRUnavailable) {
		t.Fatalf("commit failure err = %v, want unavailable", err)
	}
	if len(factIndexRecords(t, s)) != 0 {
		t.Fatal("failed commit left fact indexes")
	}
	if got, err := s.loadObservations(t.Context(), factTestDirection, factTestTenure, factTestCycle); err != nil || len(got) != 0 {
		t.Fatalf("failed commit left observations: %d err=%v", len(got), err)
	}
	receipt, err := s.get(t.Context(), okrStateCollection, okrReceiptKey(factTestDirection, factTestTenure, "artifact:failed-1"))
	if err != nil || receipt != nil {
		t.Fatalf("failed commit left receipt: %v err=%v", receipt, err)
	}
}

// TestFactCommitConflictLeavesNoOrphanOnPersistentCASFailure forces a conflict for one artifact across all
// retries and asserts nothing from that batch is visible.
func TestFactCommitConflictLeavesNoOrphanOnPersistentCASFailure(t *testing.T) {
	s, records := factTestStore(t)
	recorder := &batchRecorder{memoryRecords: records}
	recorder.before = func(req modapi.RecordCommitRequest) error {
		for _, op := range req.Ops {
			if op.Collection == okrEvidenceCollection && len(op.Key) > 0 && string(op.Key) == okrFactKey(factTestDirection, factTestTenure, factTestCycle, "conflict-1") {
				return modapi.ErrRecordConflict
			}
		}
		return nil
	}
	s.records = recorder

	_, err := s.ingestArtifact(t.Context(), factBenchmark("conflict-1", time.Now(), 90))
	if !errors.Is(err, errOKRConflict) {
		t.Fatalf("err = %v, want conflict after retries", err)
	}
	if len(factIndexRecords(t, s)) != 0 {
		t.Fatal("conflicted batch left fact indexes")
	}
	obs, err := s.loadObservations(t.Context(), factTestDirection, factTestTenure, factTestCycle)
	if err != nil || len(obs) != 0 {
		t.Fatalf("conflicted batch left observations: %d err=%v", len(obs), err)
	}
}

// protectionRaceRecords injects a bound-collection protection enablement between the ordinary write's preflight
// read and its atomic commit, without any clock wait.
type protectionRaceRecords struct {
	*memoryRecords
	t     *testing.T
	store *okrStore
	once  sync.Once
}

func (r *protectionRaceRecords) Commit(ctx context.Context, req modapi.RecordCommitRequest) (modapi.RecordCommitResult, error) {
	ordinary := false
	for _, op := range req.Ops {
		if op.Op == modapi.RecordOpCheck &&
			op.Collection == okrStateCollection &&
			string(op.Key) == okrProtectionKey(factTestDirection, factTestTenure) {
			ordinary = true
		}
	}
	if ordinary {
		r.once.Do(func() {
			op, enabled, err := r.store.protectionEnableOp(ctx, factTestDirection, factTestTenure, factTestCycle)
			if err != nil || !enabled {
				r.t.Fatalf("race enable protection: enabled=%v err=%v", enabled, err)
			}
			if _, err := r.memoryRecords.Commit(ctx, modapi.RecordCommitRequest{Ops: []modapi.RecordOperation{op}}); err != nil {
				r.t.Fatalf("race protection commit: %v", err)
			}
		})
	}
	return r.memoryRecords.Commit(ctx, req)
}

// TestOrdinaryWriteIsBlockedAtomicallyByConcurrentProtection covers both ordinary observations and unbound
// artifact ingest racing a bound collection enablement.
func TestOrdinaryWriteIsBlockedAtomicallyByConcurrentProtection(t *testing.T) {
	for _, kind := range []string{"observation", "artifact"} {
		t.Run(kind, func(t *testing.T) {
			s, records := factTestStore(t)
			race := &protectionRaceRecords{memoryRecords: records, t: t}
			race.store = s
			s.records = race

			if kind == "observation" {
				_, err := s.recordObservation(t.Context(),
					okrObservationRequest(factTestDirection, factTestTenure, factTestCycle, "race-obs", "head", 1, 5))
				if !errors.Is(err, errOKRProtected) {
					t.Fatalf("observation err = %v, want protected", err)
				}
			} else {
				_, err := s.ingestArtifact(t.Context(), factBenchmark("race-artifact", time.Now(), 90))
				if !errors.Is(err, errOKRProtected) {
					t.Fatalf("artifact err = %v, want protected", err)
				}
			}

			state, _, err := s.protection(t.Context(), factTestDirection, factTestTenure)
			if err != nil || state == nil {
				t.Fatalf("protection state = %+v err=%v", state, err)
			}
			indexes := factIndexRecords(t, s)
			if len(indexes) != 0 {
				t.Fatal("blocked race wrote fact indexes")
			}
			obs, err := s.loadObservations(t.Context(), factTestDirection, factTestTenure, factTestCycle)
			if err != nil || len(obs) != 0 {
				t.Fatalf("blocked race wrote observations: %d err=%v", len(obs), err)
			}
		})
	}
}

// TestConcurrentArtifactCASWritesStayCoherent races distinct reports; every index must resolve to a coherent
// same-batch snapshot and the board's current observation must resolve to one of them. The record engine
// serializes compare-and-swap batches; a loser retries with the same idempotency key, exactly as the scheduler
// and HTTP callers do.
func TestConcurrentArtifactCASWritesStayCoherent(t *testing.T) {
	s, _ := factTestStore(t)
	const n = 8
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, n)
	base := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			req := factBenchmark(fmt.Sprintf("concurrent-%02d", i), base.Add(time.Duration(i)*time.Minute), float64(90+i))
			var err error
			for attempt := 0; attempt < 20; attempt++ {
				_, err = s.ingestArtifact(t.Context(), req)
				if err == nil || !errors.Is(err, errOKRConflict) {
					break
				}
			}
			errs <- err
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent ingest: %v", err)
		}
	}

	indexes := factIndexRecords(t, s)
	if len(indexes) != n {
		t.Fatalf("indexes = %d, want %d", len(indexes), n)
	}
	keys := map[string]bool{}
	for _, index := range indexes {
		if keys[index.FactKey] {
			t.Fatalf("duplicate fact key %s", index.FactKey)
		}
		keys[index.FactKey] = true
		snapshot := factSnapshotByKey(t, s, index.FactKey)
		if !containsID(snapshot.ObservationIDs, index.ObservationID) {
			t.Fatalf("dangling index %+v", index)
		}
	}
	board := boardSeries(t, s, factTestDirection, factTestTenure, "latency", "primary")
	current, err := s.loadCurrentFactSnapshot(t.Context(), factTestDirection, factTestTenure, factTestCycle, board)
	if err != nil || current == nil {
		t.Fatalf("current readback = %+v err=%v", current, err)
	}
	if !keys[okrFactKey(factTestDirection, factTestTenure, factTestCycle, current.ArtifactID)] {
		t.Fatalf("current snapshot %s has no index", current.ArtifactID)
	}
}

func containsID(ids []okrwire.ObservationID, want okrwire.ObservationID) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}

// TestTenureResolutionConvergesHTTPReadAndMCP writes manager and web on one scope, with legacy unbound data
// remaining readable until the manager tenure owns a binding/protection record.
func TestTenureResolutionConvergesHTTPReadAndMCP(t *testing.T) {
	ctx := t.Context()
	const managerTenure = "tenure-manager-uuid"

	// Seed unbound legacy data under the historical "current" scope before the manager tenure port exists,
	// exactly as an upgrade of an in-place direction would find it.
	s := newOKRStore(newMemoryRecords())
	s.now = func() time.Time { return time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC) }
	okrAuthorize(t, s, factTestDirection, okrInitialTenure)
	if _, err := s.saveCycle(ctx, okrCycleRequest(factTestDirection, okrInitialTenure, factTestCycle, okrwire.CycleStatusActive)); err != nil {
		t.Fatal(err)
	}

	// The manager now reports the live UUID-style seat tenure.
	reader := &tenureFake{tenure: managerTenure}
	s.directions = reader
	s.lead = reader

	// Before the manager tenure is in use, omitted/"current"/manager-tenure requests all resolve to the legacy scope.
	for _, requested := range []string{"", okrInitialTenure, managerTenure} {
		got, err := s.resolveTenure(ctx, factTestDirection, requested)
		if err != nil || got != okrInitialTenure {
			t.Fatalf("resolveTenure(%q) = %q err=%v, want %q", requested, got, err, okrInitialTenure)
		}
	}
	// MCP lead auth must not reject "current" and must return the same storage scope.
	tenure, err := s.authorizeLeadCall(ctx, modapi.ToolCall{Session: factTestDirection}, factTestDirection, "")
	if err != nil || string(tenure) != okrInitialTenure {
		t.Fatalf("authorizeLeadCall empty = %q err=%v, want %q", tenure, err, okrInitialTenure)
	}
	tenure, err = s.authorizeLeadCall(ctx, modapi.ToolCall{Session: factTestDirection}, factTestDirection, okrwire.TenureID(okrInitialTenure))
	if err != nil || string(tenure) != okrInitialTenure {
		t.Fatalf("authorizeLeadCall current = %q err=%v, want %q", tenure, err, okrInitialTenure)
	}
	// The board reached by the HTTP read path (empty tenure) shows the legacy active cycle.
	board, err := s.board(ctx, okrwire.DirectionQuery{DirectionID: okrwire.DirectionID(factTestDirection)})
	if err != nil || board.Cycle == nil || board.TenureID != okrwire.TenureID(okrInitialTenure) {
		t.Fatalf("legacy board = %+v err=%v", board, err)
	}

	// A different explicit tenure is still a stale-term rejection on the MCP write path.
	if _, err := s.authorizeLeadCall(ctx, modapi.ToolCall{Session: factTestDirection}, factTestDirection, "other-term"); !errors.Is(err, errOKRForbidden) {
		t.Fatalf("foreign tenure err = %v, want forbidden", err)
	}

	// Once the scheduler binds/protects the manager tenure, resolution moves there for every path.
	op, enabled, err := s.protectionEnableOp(ctx, factTestDirection, managerTenure, factTestCycle)
	if err != nil || !enabled {
		t.Fatalf("enable manager protection: enabled=%v err=%v", enabled, err)
	}
	if err := s.commit(ctx, []modapi.RecordOperation{op}); err != nil {
		t.Fatal(err)
	}
	got, err := s.resolveTenure(ctx, factTestDirection, "")
	if err != nil || got != managerTenure {
		t.Fatalf("post-binding resolve = %q err=%v, want %q", got, err, managerTenure)
	}
	tenure, err = s.authorizeLeadCall(ctx, modapi.ToolCall{Session: factTestDirection}, factTestDirection, "")
	if err != nil || string(tenure) != managerTenure {
		t.Fatalf("post-binding MCP tenure = %q err=%v, want %q", tenure, err, managerTenure)
	}
}

type tenureFake struct {
	modapi.WorkspaceConfigPort
	tenure string
}

func (f *tenureFake) Direction(_ context.Context, id modapi.WorkspaceDirectionID) (modapi.WorkspaceDirection, error) {
	return modapi.WorkspaceDirection{ID: id, TenureID: modapi.WorkspaceTenureID(f.tenure)}, nil
}

func (f *tenureFake) AuthorizeDirectionLead(_ context.Context, call modapi.ToolCall, id modapi.WorkspaceDirectionID) (modapi.WorkspaceTenureID, error) {
	if call.Session == "" || call.Session != modapi.WorkspaceSessionID(id) {
		return "", modapi.ErrWorkspaceLeadUnauthorized
	}
	return modapi.WorkspaceTenureID(f.tenure), nil
}

type fakeFactContracts struct {
	spec okrwire.FactSpec
}

func (f *fakeFactContracts) Direction(_ context.Context, id modapi.WorkspaceDirectionID) (modapi.WorkspaceDirection, error) {
	return modapi.WorkspaceDirection{ID: id, TenureID: modapi.WorkspaceTenureID(factTestTenure)}, nil
}

func (f *fakeFactContracts) FactContract(_ context.Context, _ string, version string) (okrwire.FactSpec, bool, error) {
	if version != f.spec.Version {
		return okrwire.FactSpec{}, false, nil
	}
	return f.spec, true, nil
}

func countLatencySpec(version string) okrwire.FactSpec {
	return okrwire.FactSpec{
		Version:      version,
		RowKey:       "target",
		PopulationID: "all",
		Columns:      []okrwire.FactColumn{{ID: "target", Type: okrwire.FactColumnTypeID, Required: true}},
		Reductions: []okrwire.MetricReduction{
			{ID: "latency", Op: okrwire.MetricReductionCount},
		},
	}
}

// TestStructuredReportFactSnapshotDerivesObservation exercises the #41238 contract through the atomic batch.
func TestStructuredReportFactSnapshotDerivesObservation(t *testing.T) {
	s, _ := factTestStore(t)
	s.directions = &fakeFactContracts{spec: countLatencySpec("latency-v1")}
	ctx := t.Context()
	at := time.Date(2026, 12, 22, 11, 0, 0, 0, time.UTC)
	rows := []okrwire.FactRow{
		{Values: map[okrwire.FactColumnID]okrwire.FactValue{"target": {Kind: okrwire.FactValueID, ID: "row-a"}}},
		{Values: map[okrwire.FactColumnID]okrwire.FactValue{"target": {Kind: okrwire.FactValueID, ID: "row-b"}}},
		{Values: map[okrwire.FactColumnID]okrwire.FactValue{"target": {Kind: okrwire.FactValueID, ID: "row-c"}}},
	}
	req := okrwire.ArtifactIngestRequest{
		DirectionID: okrwire.DirectionID(factTestDirection), TenureID: okrwire.TenureID(factTestTenure),
		CycleID: okrwire.CycleID(factTestCycle), ArtifactID: "structured-1", SourceRef: "script://stage",
		Kind: okrwire.ArtifactStructuredReport, MeasuredAt: at,
		Structured: &okrwire.StructuredReport{
			SchemaVersion: "latency-v1", Rows: rows,
			Provenance: okrwire.FactProvenance{Kind: okrwire.FactProvenanceScriptMeasured, ScriptID: "stage-script", ApprovalID: "approval-1"},
		},
	}
	result, err := s.ingestArtifact(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Results) != 1 {
		t.Fatalf("results = %+v, want one derived observation", result.Results)
	}
	board := boardSeries(t, s, factTestDirection, factTestTenure, "latency", "primary")
	resolved, err := s.loadCurrentFactSnapshot(ctx, factTestDirection, factTestTenure, factTestCycle, board)
	if err != nil || resolved == nil {
		t.Fatalf("readback = %+v err=%v", resolved, err)
	}
	if resolved.FactSet == nil || resolved.FactSet.RowCount != 3 || resolved.FactSet.Digest == "" {
		t.Fatalf("fact set = %+v", resolved.FactSet)
	}
	if len(resolved.Readings) != 1 || resolved.Readings[0].Value != 3 {
		t.Fatalf("readings = %+v, want count 3", resolved.Readings)
	}
}

// TestFactSnapshotPrefixesDoNotMixEvidence scans are bounded by their own prefix and never include e/ evidence.
func TestFactSnapshotPrefixesDoNotMixEvidence(t *testing.T) {
	s, _ := factTestStore(t)
	ctx := t.Context()
	if err := s.recordEvidence(ctx, factTestDirection, factTestTenure, factTestCycle, []okrwire.Evidence{
		{ID: "ev-1", Kind: okrwire.EvidenceMilestone, Title: "done", OccurredAt: time.Now()},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ingestArtifact(ctx, factBenchmark("mix-1", time.Now(), 88)); err != nil {
		t.Fatal(err)
	}
	facts, err := s.scanAll(ctx, okrEvidenceCollection, modapi.RecordScanSortAsc,
		okrFactPrefix(factTestDirection, factTestTenure, factTestCycle),
		okrPrefixEnd(okrFactPrefix(factTestDirection, factTestTenure, factTestCycle)))
	if err != nil || len(facts) != 1 {
		t.Fatalf("facts = %d err=%v", len(facts), err)
	}
	evidence, err := s.loadEvidence(ctx, factTestDirection, factTestTenure, factTestCycle)
	if err != nil || len(evidence) != 1 {
		t.Fatalf("evidence = %d err=%v", len(evidence), err)
	}
}
