package taskworkspace

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

// failingDirectionReader models a transient manager Direction lookup failure.
type failingDirectionReader struct{ err error }

func (f *failingDirectionReader) Direction(_ context.Context, _ modapi.WorkspaceDirectionID) (modapi.WorkspaceDirection, error) {
	return modapi.WorkspaceDirection{}, f.err
}

// TestExplicitCurrentTenureStaysAddressableAfterBinding proves the P1 fix: "current" is the literal legacy tenure
// ID and remains selectable after the manager tenure owns state; only an omitted request means "the live tenure".
func TestExplicitCurrentTenureStaysAddressableAfterBinding(t *testing.T) {
	ctx := t.Context()
	const managerTenure = "tenure-manager-uuid"

	s := newOKRStore(newMemoryRecords())
	s.now = func() time.Time { return time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC) }
	okrAuthorize(t, s, factTestDirection, okrInitialTenure)
	if _, err := s.saveCycle(ctx, okrCycleRequest(factTestDirection, okrInitialTenure, factTestCycle, okrwire.CycleStatusActive)); err != nil {
		t.Fatal(err)
	}
	reader := &tenureFake{tenure: managerTenure}
	s.directions = reader
	s.lead = reader

	op, enabled, err := s.protectionEnableOp(ctx, factTestDirection, managerTenure, factTestCycle)
	if err != nil || !enabled {
		t.Fatalf("enable protection: enabled=%v err=%v", enabled, err)
	}
	if err := s.commit(ctx, []modapi.RecordOperation{op}); err != nil {
		t.Fatal(err)
	}

	// Omitted request converges to the live manager scope.
	got, err := s.resolveTenure(ctx, factTestDirection, "")
	if err != nil || got != managerTenure {
		t.Fatalf("empty resolve = %q err=%v, want %q", got, err, managerTenure)
	}
	// Explicit "current" is preserved as the historical scope instead of being rewritten to omitted.
	got, err = s.resolveTenure(ctx, factTestDirection, okrInitialTenure)
	if err != nil || got != okrInitialTenure {
		t.Fatalf("explicit current resolve = %q err=%v, want %q", got, err, okrInitialTenure)
	}
	board, err := s.board(ctx, okrwire.DirectionQuery{
		DirectionID: okrwire.DirectionID(factTestDirection), TenureID: okrwire.TenureID(okrInitialTenure),
	})
	if err != nil {
		t.Fatalf("legacy board: %v", err)
	}
	if board.TenureID != okrwire.TenureID(okrInitialTenure) || board.Cycle == nil ||
		board.Cycle.Cycle.ID != okrwire.CycleID(factTestCycle) {
		t.Fatalf("legacy board = %+v, want the current-scope cycle", board)
	}

	// Lead writes still pin to the live manager tenure even when the body names the legacy literal.
	tenure, err := s.authorizeLeadCall(ctx, modapi.ToolCall{Session: factTestDirection}, factTestDirection, okrwire.TenureID(okrInitialTenure))
	if err != nil || string(tenure) != managerTenure {
		t.Fatalf("lead current = %q err=%v, want live %q", tenure, err, managerTenure)
	}
}

// TestManagerTenureLookupFailureFailsClosed proves the P2 fix: a Direction error is returned rather than treating
// the manager UUID as an explicit historical tenure, on both omitted and explicit requests and on lead calls.
func TestManagerTenureLookupFailureFailsClosed(t *testing.T) {
	ctx := t.Context()
	lookupErr := errors.New("direction service unavailable")
	s := newOKRStore(newMemoryRecords())
	s.directions = &failingDirectionReader{err: lookupErr}

	if _, err := s.managerTenure(ctx, factTestDirection); !errors.Is(err, lookupErr) {
		t.Fatalf("managerTenure err = %v, want lookup error", err)
	}
	for _, requested := range []string{"", "tenure-manager-uuid", okrInitialTenure} {
		_, err := s.resolveTenure(ctx, factTestDirection, requested)
		if !errors.Is(err, lookupErr) {
			t.Fatalf("resolveTenure(%q) err = %v, want fail-closed lookup error", requested, err)
		}
	}

	// Lead authorization succeeds first, but the follow-up tenure resolution must still fail closed.
	s.lead = &tenureFake{tenure: "tenure-manager-uuid"}
	_, err := s.authorizeLeadCall(ctx, modapi.ToolCall{Session: factTestDirection}, factTestDirection, "")
	if !errors.Is(err, lookupErr) {
		t.Fatalf("authorizeLeadCall err = %v, want lookup error", err)
	}
}

// TestStructuredArtifactEnvelopeValidation covers the P2 finding: structured reports run the shared envelope
// checks, so empty IDs, missing measured_at, bad commits and mixed payloads are rejected before any record write.
func TestStructuredArtifactEnvelopeValidation(t *testing.T) {
	ctx := t.Context()
	s, _ := factTestStore(t)
	at := time.Date(2026, 12, 22, 11, 0, 0, 0, time.UTC)

	validStructured := func() okrwire.ArtifactIngestRequest {
		req := presentationIngestRequest(2, "artifact-envelope", at)
		return req
	}

	invalid := []struct {
		name string
		mut  func(*okrwire.ArtifactIngestRequest)
	}{
		{"empty artifact id", func(r *okrwire.ArtifactIngestRequest) { r.ArtifactID = "" }},
		{"empty source ref", func(r *okrwire.ArtifactIngestRequest) { r.SourceRef = "" }},
		{"missing measured at", func(r *okrwire.ArtifactIngestRequest) { r.MeasuredAt = time.Time{} }},
		{"bad main commit", func(r *okrwire.ArtifactIngestRequest) { r.MainCommit = "not-a-commit" }},
		{"bad base commit", func(r *okrwire.ArtifactIngestRequest) { r.BaseCommit = "zz" }},
		{"structured plus benchmark", func(r *okrwire.ArtifactIngestRequest) {
			r.Benchmark = &okrwire.BenchmarkReport{}
		}},
		{"structured plus code scale", func(r *okrwire.ArtifactIngestRequest) {
			r.CodeScale = &okrwire.CodeScaleReport{}
		}},
		{"code scale plus structured", func(r *okrwire.ArtifactIngestRequest) {
			r.Kind = okrwire.ArtifactCodeScaleReport
		}},
		{"benchmark plus structured", func(r *okrwire.ArtifactIngestRequest) {
			r.Kind = okrwire.ArtifactBenchmarkReport
		}},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			req := validStructured()
			tc.mut(&req)
			if err := validateArtifactEnvelope(req); err == nil {
				t.Fatal("envelope validation must reject")
			}
			_, err := s.ingestArtifact(ctx, req)
			if !errors.Is(err, errOKRInvalid) {
				t.Fatalf("ingest err = %v, want invalid", err)
			}
		})
	}

	// The valid envelope passes the shared validator; contract resolution happens afterwards.
	if err := validateArtifactEnvelope(validStructured()); err != nil {
		t.Fatalf("valid structured envelope rejected: %v", err)
	}

	// Two reports with empty artifact ids must be rejected before deterministic key construction, so they can
	// never collide on the same observation/fact keys.
	emptyID := validStructured()
	emptyID.ArtifactID = ""
	for i := 0; i < 2; i++ {
		if _, err := s.ingestArtifact(ctx, emptyID); !errors.Is(err, errOKRInvalid) {
			t.Fatalf("empty artifact id ingest %d err = %v", i, err)
		}
	}
	if indexes := factIndexRecords(t, s); len(indexes) != 0 {
		t.Fatalf("rejected reports wrote %d fact indexes", len(indexes))
	}
}

// TestStructuredSnapshotEncodedSizeBound proves the P2 fix: an encoded okrFactSnapshot above the 96 KiB record
// cap is rejected before storage instead of failing inside the atomic commit.
func TestStructuredSnapshotEncodedSizeBound(t *testing.T) {
	s, _ := presentationTestStore(t, widePresentationSpec(presTestVersion))
	at := time.Date(2026, 12, 22, 11, 0, 0, 0, time.UTC)
	req := presentationIngestRequest(0, "artifact-oversized", at)
	req.Structured.Rows = widePresentationRows(60)

	_, err := s.ingestArtifact(t.Context(), req)
	if !errors.Is(err, errOKRInvalid) {
		t.Fatalf("ingest err = %v, want invalid", err)
	}
	if !strings.Contains(err.Error(), "record limit") && !strings.Contains(err.Error(), "96") {
		t.Fatalf("error should name the record limit: %v", err)
	}
	if indexes := factIndexRecords(t, s); len(indexes) != 0 {
		t.Fatalf("oversized snapshot wrote %d indexes", len(indexes))
	}
}

// TestStructuredObservationPersistsContractFingerprint proves the P2 fix end to end: the derived observation and
// the fact set both carry the canonical fingerprint that reconciliation compares.
func TestStructuredObservationPersistsContractFingerprint(t *testing.T) {
	s, _ := presentationTestStore(t, presentationFiveColumnSpec(presTestVersion))
	at := time.Date(2026, 12, 22, 11, 0, 0, 0, time.UTC)
	if _, err := s.ingestArtifact(t.Context(), presentationIngestRequest(3, "artifact-fp", at)); err != nil {
		t.Fatal(err)
	}
	indexes := factIndexRecords(t, s)
	if len(indexes) != 1 {
		t.Fatalf("indexes = %d", len(indexes))
	}
	snapshot := factSnapshotByKey(t, s, indexes[0].FactKey)
	if snapshot.FactSet == nil || snapshot.FactSet.ContractFingerprint == "" {
		t.Fatalf("fact set fingerprint missing: %+v", snapshot.FactSet)
	}
	observations, err := s.loadObservations(t.Context(), factTestDirection, factTestTenure, factTestCycle)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, observation := range observations {
		if observation.ArtifactKind != okrwire.ArtifactStructuredReport {
			continue
		}
		found = true
		if observation.FactContractFingerprint != snapshot.FactSet.ContractFingerprint {
			t.Fatalf("observation fingerprint %q != snapshot %q",
				observation.FactContractFingerprint, snapshot.FactSet.ContractFingerprint)
		}
	}
	if !found {
		t.Fatal("structured observation not found")
	}
}
