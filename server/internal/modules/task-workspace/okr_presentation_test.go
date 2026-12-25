package taskworkspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

const (
	presTestVersion = "pres-v1"
	presTestPrefix  = "presrow"
)

type mutableFactContracts struct {
	spec okrwire.FactSpec
	err  error
}

func (m *mutableFactContracts) Direction(_ context.Context, id modapi.WorkspaceDirectionID) (modapi.WorkspaceDirection, error) {
	return modapi.WorkspaceDirection{ID: id, TenureID: modapi.WorkspaceTenureID(factTestTenure)}, nil
}

func (m *mutableFactContracts) FactContract(_ context.Context, _ string, version string) (okrwire.FactSpec, bool, error) {
	if m.err != nil {
		return okrwire.FactSpec{}, false, m.err
	}
	if version != m.spec.Version {
		return okrwire.FactSpec{}, false, nil
	}
	return m.spec, true, nil
}

func presentationFiveColumnSpec(version string) okrwire.FactSpec {
	return okrwire.FactSpec{
		Version:      version,
		RowKey:       "target",
		PopulationID: "all",
		Columns: []okrwire.FactColumn{
			{ID: "target", Type: okrwire.FactColumnTypeID, Required: true},
			{ID: "platform", Type: okrwire.FactColumnEnum, Enum: []string{"ios", "android"}, Required: true},
			{ID: "stage", Type: okrwire.FactColumnEnum, Enum: []string{"planned", "active", "done"}},
			{ID: "pct", Type: okrwire.FactColumnNumber, Unit: "%"},
			{ID: "score", Type: okrwire.FactColumnNumber},
		},
		Reductions: []okrwire.MetricReduction{{ID: "latency", Op: okrwire.MetricReductionCount}},
	}
}

func presentationRows(n int) []okrwire.FactRow {
	rows := make([]okrwire.FactRow, 0, n)
	for i := 0; i < n; i++ {
		pct := float64(i)
		key := presTestPrefix + "-" + strings.Repeat("0", 3-len(itoaTest(i))) + itoaTest(i)
		rows = append(rows, okrwire.FactRow{Values: map[okrwire.FactColumnID]okrwire.FactValue{
			"target":   {Kind: okrwire.FactValueID, ID: okrwire.FactCellID(key)},
			"platform": {Kind: okrwire.FactValueEnum, Enum: "ios"},
			"stage":    {Kind: okrwire.FactValueEnum, Enum: []string{"planned", "active", "done"}[i%3]},
			"pct":      {Kind: okrwire.FactValueNumber, Number: &pct},
			"score":    {Kind: okrwire.FactValueMissing},
		}})
	}
	return rows
}

func itoaTest(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func presentationIngestRequest(n int, artifact string, at time.Time) okrwire.ArtifactIngestRequest {
	return okrwire.ArtifactIngestRequest{
		DirectionID: okrwire.DirectionID(factTestDirection), TenureID: okrwire.TenureID(factTestTenure),
		CycleID: okrwire.CycleID(factTestCycle), ArtifactID: okrwire.ArtifactID(artifact), SourceRef: "script://stage-matrix",
		Kind: okrwire.ArtifactStructuredReport, MeasuredAt: at,
		Structured: &okrwire.StructuredReport{
			SchemaVersion: presTestVersion, Rows: presentationRows(n),
			Provenance: okrwire.FactProvenance{Kind: okrwire.FactProvenanceScriptMeasured, ScriptID: "stage-script", ApprovalID: "approval-1"},
		},
	}
}

func presentationTestStore(t *testing.T, spec okrwire.FactSpec) (*okrStore, *mutableFactContracts) {
	t.Helper()
	s, _ := factTestStore(t)
	contracts := &mutableFactContracts{spec: spec}
	s.directions = contracts
	s.lead = &tenureFake{tenure: factTestTenure}
	return s, contracts
}

func publishPresentation(t *testing.T, s *okrStore, kind okrwire.PresentationKind, expected uint64) okrwire.PresentationLayout {
	t.Helper()
	in := okrwire.PresentationSpec{SchemaVersion: presTestVersion, Kind: kind}
	switch kind {
	case okrwire.PresentationTable, okrwire.PresentationMatrixGrid:
		in.Columns = []okrwire.PresentationColumnRef{{ID: "target"}, {ID: "stage"}, {ID: "pct"}}
	case okrwire.PresentationChart:
		in.Series = []okrwire.PresentationSeriesRef{{Column: "pct"}}
		in.ChartKind = "bar"
	}
	layout, err := s.writePresentation(t.Context(), okrPresentationWrite{
		DirectionID: okrwire.DirectionID(factTestDirection), ExpectedRevision: expected, Spec: in,
	}, factTestTenure, expected == 0)
	if err != nil {
		t.Fatalf("publish %s: %v", kind, err)
	}
	return layout
}

func presentationBoard(t *testing.T, s *okrStore) okrwire.Board {
	t.Helper()
	board, err := s.board(t.Context(), okrwire.DirectionQuery{
		DirectionID: okrwire.DirectionID(factTestDirection), TenureID: okrwire.TenureID(factTestTenure),
	})
	if err != nil {
		t.Fatal(err)
	}
	return board
}

func matrixLabels(t *testing.T, view json.RawMessage) []string {
	t.Helper()
	labels, err := matrixLabelsRaw(view)
	if err != nil {
		t.Fatal(err)
	}
	return labels
}

func matrixLabelsRaw(view json.RawMessage) ([]string, error) {
	var decoded struct {
		Sections []struct {
			Items []struct {
				Type      string   `json:"type"`
				RowLabels []string `json:"row_labels"`
			} `json:"items"`
		} `json:"sections"`
	}
	if err := json.Unmarshal(view, &decoded); err != nil {
		return nil, err
	}
	if len(decoded.Sections) != 1 || len(decoded.Sections[0].Items) != 1 {
		return nil, errors.New("bad matrix sections")
	}
	item := decoded.Sections[0].Items[0]
	if item.Type != "matrix_grid" {
		return nil, fmt.Errorf("type = %q", item.Type)
	}
	return item.RowLabels, nil
}

// TestPresentationSameBatchPagination verifies the issue's real-scale case: 144 rows x 5 columns page at 16 rows for
// matrix_grid (9 pages), 100 for table (2 pages) and 120 points for chart (2 pages), all pinned to one FactSnapshot.
func TestPresentationSameBatchPagination(t *testing.T) {
	s, _ := presentationTestStore(t, presentationFiveColumnSpec(presTestVersion))
	at := time.Date(2026, 12, 22, 11, 0, 0, 0, time.UTC)
	if _, err := s.ingestArtifact(t.Context(), presentationIngestRequest(144, "artifact-144", at)); err != nil {
		t.Fatal(err)
	}
	layout := publishPresentation(t, s, okrwire.PresentationMatrixGrid, 0)
	if layout.Revision != 1 || layout.ContractFingerprint == "" {
		t.Fatalf("layout = %+v", layout)
	}

	var firstID okrwire.ObservationID
	var firstDigest string
	allLabels := make([]string, 0, 144)
	for page := 1; page <= 9; page++ {
		board := presentationBoard(t, s)
		observationID := ""
		if page > 1 {
			observationID = string(firstID)
		}
		if err := s.attachPresentation(t.Context(), &board, observationID, page); err != nil {
			t.Fatalf("attach page %d: %v", page, err)
		}
		pv := board.Presentation
		if pv == nil || pv.Status != okrwire.PresentationActive {
			t.Fatalf("page %d view = %+v", page, pv)
		}
		if pv.Page != page || pv.PageSize != okr.PresentationMatrixPageRows || pv.TotalRows != 144 {
			t.Fatalf("page %d meta = %+v", page, pv)
		}
		if pv.HasMore != (page < 9) {
			t.Fatalf("page %d has_more=%v", page, pv.HasMore)
		}
		if page == 1 {
			firstID = pv.ObservationID
			firstDigest = pv.FactDigest
			if firstID == "" || firstDigest == "" {
				t.Fatalf("identity missing: %+v", pv)
			}
		} else {
			if pv.ObservationID != firstID || pv.FactDigest != firstDigest {
				t.Fatalf("page %d crossed batches: id=%q/%q digest=%q/%q", page, pv.ObservationID, firstID, pv.FactDigest, firstDigest)
			}
		}
		// Every page must pass the narrow static ContextView admission (32 KiB, no actions/$expr/model).
		if _, err := modapi.ParseReadOnlyContextView(pv.View); err != nil {
			t.Fatalf("page %d rejected by wire parser: %v", page, err)
		}
		allLabels = append(allLabels, matrixLabels(t, pv.View)...)
	}
	if len(allLabels) != 144 {
		t.Fatalf("labels = %d, want 144", len(allLabels))
	}
	seen := map[string]bool{}
	for _, label := range allLabels {
		if seen[label] {
			t.Fatalf("duplicate row label across pages: %q", label)
		}
		seen[label] = true
	}

	// Table pages: 100 + 44.
	tableLayout := publishPresentation(t, s, okrwire.PresentationTable, 1)
	if tableLayout.Revision != 2 {
		t.Fatalf("table revision = %d", tableLayout.Revision)
	}
	for page, want := range map[int]int{1: 100, 2: 44} {
		board := presentationBoard(t, s)
		if err := s.attachPresentation(t.Context(), &board, string(firstID), page); err != nil {
			t.Fatal(err)
		}
		pv := board.Presentation
		if pv.Status != okrwire.PresentationActive || pv.PageSize != okr.PresentationTablePageRows {
			t.Fatalf("table page %d: %+v", page, pv)
		}
		if _, err := modapi.ParseReadOnlyContextView(pv.View); err != nil {
			t.Fatalf("table page %d invalid view: %v", page, err)
		}
		var decoded struct {
			Sections []struct {
				Items []struct {
					Rows [][]string `json:"rows"`
				} `json:"items"`
			} `json:"sections"`
		}
		if err := json.Unmarshal(pv.View, &decoded); err != nil {
			t.Fatal(err)
		}
		if got := len(decoded.Sections[0].Items[0].Rows); got != want {
			t.Fatalf("table page %d rows=%d want %d", page, got, want)
		}
	}

	// Chart pages: wire point cap 120; 144 rows -> 120 + 24.
	chartLayout, err := s.writePresentation(t.Context(), okrPresentationWrite{
		DirectionID: okrwire.DirectionID(factTestDirection), ExpectedRevision: 2,
		Spec: okrwire.PresentationSpec{SchemaVersion: presTestVersion, Kind: okrwire.PresentationChart,
			Series: []okrwire.PresentationSeriesRef{{Column: "pct"}}},
	}, factTestTenure, false)
	if err != nil || chartLayout.Revision != 3 {
		t.Fatalf("chart update: %+v err=%v", chartLayout, err)
	}
	for page, want := range map[int]int{1: 120, 2: 24} {
		board := presentationBoard(t, s)
		if err := s.attachPresentation(t.Context(), &board, string(firstID), page); err != nil {
			t.Fatal(err)
		}
		pv := board.Presentation
		if pv.Status != okrwire.PresentationActive || pv.PageSize != okr.PresentationChartPageRows {
			t.Fatalf("chart page %d: %+v", page, pv)
		}
		if _, err := modapi.ParseReadOnlyContextView(pv.View); err != nil {
			t.Fatalf("chart page %d invalid: %v", page, err)
		}
		var chart struct {
			Sections []struct {
				Items []struct {
					Series []struct {
						Points []json.RawMessage `json:"points"`
					} `json:"series"`
				} `json:"items"`
			} `json:"sections"`
		}
		if err := json.Unmarshal(pv.View, &chart); err != nil {
			t.Fatal(err)
		}
		if got := len(chart.Sections[0].Items[0].Series[0].Points); got != want {
			t.Fatalf("chart page %d points=%d want %d", page, got, want)
		}
	}
}

// TestPresentationDefaultBoardAndGuidanceNeverCarryFactRows proves the opt-in boundary: without the explicit read
// parameter the board and Guidance context have no presentation block and no fact row values.
func TestPresentationDefaultBoardAndGuidanceNeverCarryFactRows(t *testing.T) {
	s, _ := presentationTestStore(t, presentationFiveColumnSpec(presTestVersion))
	at := time.Date(2026, 12, 22, 11, 0, 0, 0, time.UTC)
	if _, err := s.ingestArtifact(t.Context(), presentationIngestRequest(144, "artifact-leak", at)); err != nil {
		t.Fatal(err)
	}
	publishPresentation(t, s, okrwire.PresentationTable, 0)

	board := presentationBoard(t, s)
	if board.Presentation != nil {
		t.Fatalf("default board must not carry presentation, got %+v", board.Presentation)
	}
	raw, err := json.Marshal(board)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(presTestPrefix+"-000")) || bytes.Contains(raw, []byte(`"view"`)) {
		t.Fatalf("default board leaks fact rows or view bytes: %s", raw)
	}

	guidance, err := s.guidance(t.Context(), okrwire.DirectionQuery{
		DirectionID: okrwire.DirectionID(factTestDirection), TenureID: okrwire.TenureID(factTestTenure),
	})
	if err != nil {
		t.Fatal(err)
	}
	guidanceRaw, err := json.Marshal(guidance)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(guidanceRaw, []byte("presentation")) || bytes.Contains(guidanceRaw, []byte(presTestPrefix+"-000")) {
		t.Fatalf("guidance leaks presentation/fact rows: %s", guidanceRaw)
	}
}

func TestPresentationReadStatuses(t *testing.T) {
	ctx := t.Context()

	t.Run("unconfigured", func(t *testing.T) {
		s, _ := presentationTestStore(t, presentationFiveColumnSpec(presTestVersion))
		board := presentationBoard(t, s)
		if err := s.attachPresentation(ctx, &board, "", 1); err != nil {
			t.Fatal(err)
		}
		if board.Presentation == nil || board.Presentation.Status != okrwire.PresentationUnconfigured {
			t.Fatalf("got %+v", board.Presentation)
		}
	})

	t.Run("no facts", func(t *testing.T) {
		s, _ := presentationTestStore(t, presentationFiveColumnSpec(presTestVersion))
		publishPresentation(t, s, okrwire.PresentationTable, 0)
		board := presentationBoard(t, s)
		if err := s.attachPresentation(ctx, &board, "", 1); err != nil {
			t.Fatal(err)
		}
		if board.Presentation.Status != okrwire.PresentationNoFacts || board.Presentation.View != nil {
			t.Fatalf("got %+v", board.Presentation)
		}
	})

	t.Run("contract changed", func(t *testing.T) {
		s, contracts := presentationTestStore(t, presentationFiveColumnSpec(presTestVersion))
		at := time.Date(2026, 12, 22, 11, 0, 0, 0, time.UTC)
		if _, err := s.ingestArtifact(ctx, presentationIngestRequest(3, "artifact-contract", at)); err != nil {
			t.Fatal(err)
		}
		publishPresentation(t, s, okrwire.PresentationTable, 0)
		// The registered contract gains a column; its canonical fingerprint changes while the version stays.
		contracts.spec.Columns = append(contracts.spec.Columns, okrwire.FactColumn{ID: "extra", Type: okrwire.FactColumnEnum, Enum: []string{"a", "b"}})
		board := presentationBoard(t, s)
		if err := s.attachPresentation(ctx, &board, "", 1); err != nil {
			t.Fatal(err)
		}
		if board.Presentation.Status != okrwire.PresentationContractChanged || board.Presentation.View != nil {
			t.Fatalf("got %+v", board.Presentation)
		}
	})

	t.Run("coherence conflict missing batch", func(t *testing.T) {
		s, _ := presentationTestStore(t, presentationFiveColumnSpec(presTestVersion))
		at := time.Date(2026, 12, 22, 11, 0, 0, 0, time.UTC)
		if _, err := s.ingestArtifact(ctx, presentationIngestRequest(3, "artifact-conflict", at)); err != nil {
			t.Fatal(err)
		}
		publishPresentation(t, s, okrwire.PresentationTable, 0)
		indexes := factIndexRecords(t, s)
		if len(indexes) != 1 {
			t.Fatalf("indexes = %d", len(indexes))
		}
		record, err := s.get(ctx, okrEvidenceCollection, indexes[0].FactKey)
		if err != nil || record == nil {
			t.Fatalf("fact record: %v %v", record, err)
		}
		if err := s.commit(ctx, []modapi.RecordOperation{okrRemove(okrEvidenceCollection, indexes[0].FactKey, modapi.RecordRevision(record.Revision))}); err != nil {
			t.Fatal(err)
		}
		board := presentationBoard(t, s)
		if err := s.attachPresentation(ctx, &board, "", 1); err != nil {
			t.Fatal(err)
		}
		if board.Presentation.Status != okrwire.PresentationCoherenceConflict {
			t.Fatalf("got %+v", board.Presentation)
		}

		// An explicit echoed observation identity is also a conflict, never a scan for a newer batch.
		board2 := presentationBoard(t, s)
		if err := s.attachPresentation(ctx, &board2, string(indexes[0].ObservationID), 1); err != nil {
			t.Fatal(err)
		}
		if board2.Presentation.Status != okrwire.PresentationCoherenceConflict {
			t.Fatalf("explicit id got %+v", board2.Presentation)
		}
	})

	t.Run("view too large", func(t *testing.T) {
		spec := widePresentationSpec(presTestVersion)
		s, _ := presentationTestStore(t, spec)
		at := time.Date(2026, 12, 22, 11, 0, 0, 0, time.UTC)
		rows := widePresentationRows(40)
		// The wire table accepts at most eight columns. Keep the fact snapshot
		// below its 96 KiB record cap while long-cell rows exceed the 32 KiB
		// ContextView cap for the eight-column projection.
		for i := range rows {
			for j := 9; j <= 15; j++ {
				delete(rows[i].Values, okrwire.FactColumnID("col-"+itoaTest(j)))
			}
		}
		req := presentationIngestRequest(0, "artifact-wide", at)
		req.Structured.Rows = rows
		if _, err := s.ingestArtifact(ctx, req); err != nil {
			t.Fatal(err)
		}
		in := okrwire.PresentationSpec{SchemaVersion: presTestVersion, Kind: okrwire.PresentationTable}
		for _, column := range spec.Columns[:8] {
			in.Columns = append(in.Columns, okrwire.PresentationColumnRef{ID: column.ID})
		}
		if _, err := s.writePresentation(ctx, okrPresentationWrite{
			DirectionID: okrwire.DirectionID(factTestDirection), ExpectedRevision: 0, Spec: in,
		}, factTestTenure, true); err != nil {
			t.Fatal(err)
		}
		board := presentationBoard(t, s)
		if err := s.attachPresentation(ctx, &board, "", 1); err != nil {
			t.Fatal(err)
		}
		if board.Presentation.Status != okrwire.PresentationViewTooLarge || board.Presentation.View != nil {
			t.Fatalf("got %+v", board.Presentation)
		}
		if board.Presentation.Reason == "" {
			t.Fatal("view_too_large must explain the validation failure")
		}
	})
}

func widePresentationSpec(version string) okrwire.FactSpec {
	columns := []okrwire.FactColumn{{ID: "target", Type: okrwire.FactColumnTypeID, Required: true}}
	for i := 1; i <= 15; i++ {
		columns = append(columns, okrwire.FactColumn{ID: okrwire.FactColumnID("col-" + itoaTest(i)), Type: okrwire.FactColumnTypeID})
	}
	return okrwire.FactSpec{
		Version: version, RowKey: "target", PopulationID: "all", Columns: columns,
		Reductions: []okrwire.MetricReduction{{ID: "latency", Op: okrwire.MetricReductionCount}},
	}
}

func widePresentationRows(n int) []okrwire.FactRow {
	long := strings.Repeat("a", 128)
	rows := make([]okrwire.FactRow, 0, n)
	for i := 0; i < n; i++ {
		values := map[okrwire.FactColumnID]okrwire.FactValue{
			"target": {Kind: okrwire.FactValueID, ID: okrwire.FactCellID("wide-" + itoaTest(i))},
		}
		for j := 1; j <= 15; j++ {
			values[okrwire.FactColumnID("col-"+itoaTest(j))] = okrwire.FactValue{Kind: okrwire.FactValueID, ID: okrwire.FactCellID(long)}
		}
		rows = append(rows, okrwire.FactRow{Values: values})
	}
	return rows
}

// TestPresentationStalenessUsesMeasuredAt advances the injected clock past the series cadence and proves the read
// recomputes freshness from the snapshot's measured_at without any timer or sleep.
func TestPresentationStalenessUsesMeasuredAt(t *testing.T) {
	records := newMemoryRecords()
	s := newOKRStore(records)
	fixed := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return fixed }
	okrAuthorize(t, s, factTestDirection, factTestTenure)
	cycleReq := okrCycleRequest(factTestDirection, factTestTenure, factTestCycle, okrwire.CycleStatusActive)
	cycleReq.Series[0].StaleAfter = time.Hour
	if _, err := s.saveCycle(t.Context(), cycleReq); err != nil {
		t.Fatal(err)
	}
	contracts := &mutableFactContracts{spec: presentationFiveColumnSpec(presTestVersion)}
	s.directions = contracts
	s.lead = &tenureFake{tenure: factTestTenure}

	at := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	if _, err := s.ingestArtifact(t.Context(), presentationIngestRequest(3, "artifact-stale", at)); err != nil {
		t.Fatal(err)
	}
	publishPresentation(t, s, okrwire.PresentationTable, 0)

	s.now = func() time.Time { return at.Add(3 * time.Hour) }

	board := presentationBoard(t, s)
	if err := s.attachPresentation(t.Context(), &board, "", 1); err != nil {
		t.Fatal(err)
	}
	pv := board.Presentation
	if pv == nil || pv.Status != okrwire.PresentationActive {
		t.Fatalf("view = %+v", pv)
	}
	if !pv.MeasuredAt.Equal(at) {
		t.Fatalf("measured_at = %v want %v", pv.MeasuredAt, at)
	}
	if pv.FreshnessState != okrwire.FreshnessStale {
		t.Fatalf("freshness = %q, want stale", pv.FreshnessState)
	}
}

// TestPresentationLeadToolsCASAndCapabilities drives the registered MCP tools through strict argument decoding.
func TestPresentationLeadToolsCASAndCapabilities(t *testing.T) {
	s, _ := presentationTestStore(t, presentationFiveColumnSpec(presTestVersion))
	at := time.Date(2026, 12, 22, 11, 0, 0, 0, time.UTC)
	if _, err := s.ingestArtifact(t.Context(), presentationIngestRequest(3, "artifact-tools", at)); err != nil {
		t.Fatal(err)
	}
	tools := okrPresentationTools(s)
	byName := map[string]modapi.MCPTool{}
	for _, tool := range tools {
		byName[tool.Name] = tool
	}
	call := modapi.ToolCall{Session: modapi.WorkspaceSessionID(factTestDirection)}

	run := func(name string, args any) (modapi.ToolResult, error) {
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		return byName[name].Run(t.Context(), modapi.ToolCall{Session: call.Session, Args: modapi.ToolArgs(raw)})
	}

	spec := okrwire.PresentationSpec{
		SchemaVersion: presTestVersion, Kind: okrwire.PresentationTable,
		Columns: []okrwire.PresentationColumnRef{{ID: "target"}, {ID: "pct"}},
	}

	if _, err := run("workspace_okr_presentation_publish", okrPresentationWriteArgs{
		DirectionID: factTestDirection, Spec: spec,
	}); err != nil {
		t.Fatalf("publish: %v", err)
	}
	if _, err := run("workspace_okr_presentation_publish", okrPresentationWriteArgs{
		DirectionID: factTestDirection, ExpectedRevision: 0, Spec: spec,
	}); !errors.Is(err, errOKRConflict) {
		t.Fatalf("duplicate publish err = %v, want conflict", err)
	}
	if _, err := run("workspace_okr_presentation_update", okrPresentationWriteArgs{
		DirectionID: factTestDirection, ExpectedRevision: 99, Spec: spec,
	}); !errors.Is(err, errOKRConflict) {
		t.Fatalf("stale update err = %v, want conflict", err)
	}
	updated, err := run("workspace_okr_presentation_update", okrPresentationWriteArgs{
		DirectionID: factTestDirection, ExpectedRevision: 1, Spec: spec,
	})
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	var layout okrwire.PresentationLayout
	if err := json.Unmarshal([]byte(updated.Text), &layout); err != nil || layout.Revision != 2 {
		t.Fatalf("update result %q err=%v", updated.Text, err)
	}
	if _, err := run("workspace_okr_presentation_clear", okrPresentationClearArgs{
		DirectionID: factTestDirection, ExpectedRevision: 1,
	}); !errors.Is(err, errOKRConflict) {
		t.Fatalf("stale clear err = %v, want conflict", err)
	}
	cleared, err := run("workspace_okr_presentation_clear", okrPresentationClearArgs{
		DirectionID: factTestDirection, ExpectedRevision: 2,
	})
	if err != nil {
		t.Fatalf("clear: %v", err)
	}
	var clearedLayout okrwire.PresentationLayout
	if err := json.Unmarshal([]byte(cleared.Text), &clearedLayout); err != nil || clearedLayout.Revision != 0 {
		t.Fatalf("clear result %q err=%v", cleared.Text, err)
	}
	// Idempotent clear of an absent layout.
	if _, err := run("workspace_okr_presentation_clear", okrPresentationClearArgs{DirectionID: factTestDirection}); err != nil {
		t.Fatalf("idempotent clear: %v", err)
	}

	caps, err := run("workspace_okr_presentation_capabilities", okrPresentationCapabilitiesArgs{
		DirectionID: factTestDirection, SchemaVersion: presTestVersion,
	})
	if err != nil {
		t.Fatal(err)
	}
	var capabilities okrPresentationCapabilities
	if err := json.Unmarshal([]byte(caps.Text), &capabilities); err != nil {
		t.Fatal(err)
	}
	if capabilities.ContractFingerprint == "" || len(capabilities.FactSpec.Columns) != 5 {
		t.Fatalf("capabilities = %+v", capabilities)
	}
	if capabilities.PageRows[string(okrwire.PresentationMatrixGrid)] != okr.PresentationMatrixPageRows {
		t.Fatalf("page rows = %+v", capabilities.PageRows)
	}

	// Unknown arguments are rejected strictly by the shared tool decoder.
	raw := modapi.ToolArgs(`{"direction_id":"dir-fact","spec":{},"surprise":true}`)
	if _, err := byName["workspace_okr_presentation_publish"].Run(t.Context(), modapi.ToolCall{Session: call.Session, Args: raw}); err == nil {
		t.Fatal("unknown argument must be rejected")
	}

	// An unauthenticated call is forbidden before any store access.
	if _, err := byName["workspace_okr_presentation_publish"].Run(t.Context(), modapi.ToolCall{Args: modapi.ToolArgs(`{"direction_id":"dir-fact","spec":{"schema_version":"pres-v1","kind":"table","columns":[{"id":"target"}]}}`)}); !errors.Is(err, errOKRForbidden) {
		t.Fatalf("unauthenticated publish err = %v, want forbidden", err)
	}
}

// TestPresentationBoardRouteOptIn exercises the existing GET board route: the view and pagination metadata are
// returned only with an explicit opt-in query, and bad page values are 400.
func TestPresentationBoardRouteOptIn(t *testing.T) {
	s, _ := presentationTestStore(t, presentationFiveColumnSpec(presTestVersion))
	at := time.Date(2026, 12, 22, 11, 0, 0, 0, time.UTC)
	if _, err := s.ingestArtifact(t.Context(), presentationIngestRequest(144, "artifact-route", at)); err != nil {
		t.Fatal(err)
	}
	publishPresentation(t, s, okrwire.PresentationMatrixGrid, 0)

	var route workspaceRoute
	for _, candidate := range okrRoutes(s) {
		if candidate.method == http.MethodGet && candidate.path == "/okr/directions/{id}" {
			route = candidate
		}
	}
	if route.handle == nil {
		t.Fatal("board route not registered")
	}

	invoke := func(target string) (int, okrwire.Board) {
		req := httptest.NewRequest(http.MethodGet, "/okr/directions/"+factTestDirection+"?"+target, nil)
		req.SetPathValue("id", factTestDirection)
		rec := httptest.NewRecorder()
		route.handle(rec, req)
		var board okrwire.Board
		if rec.Code == http.StatusOK {
			if err := json.NewDecoder(rec.Body).Decode(&board); err != nil {
				t.Fatal(err)
			}
		}
		return rec.Code, board
	}

	code, board := invoke("")
	if code != http.StatusOK || board.Presentation != nil {
		t.Fatalf("default route code=%d presentation=%+v", code, board.Presentation)
	}
	code, board = invoke("presentation=view&page=2")
	if code != http.StatusOK || board.Presentation == nil || board.Presentation.Page != 2 {
		t.Fatalf("opt-in route code=%d pv=%+v", code, board.Presentation)
	}
	if board.Presentation.Status != okrwire.PresentationActive {
		t.Fatalf("status = %q reason=%s", board.Presentation.Status, board.Presentation.Reason)
	}
	if _, err := modapi.ParseReadOnlyContextView(board.Presentation.View); err != nil {
		t.Fatal(err)
	}
	code, _ = invoke("view=1")
	if code != http.StatusOK {
		t.Fatalf("view=1 opt-in code=%d", code)
	}
	code, _ = invoke("presentation=view&page=0")
	if code != http.StatusBadRequest {
		t.Fatalf("page=0 code=%d want 400", code)
	}
	code, _ = invoke("presentation=view&page=not-a-number")
	if code != http.StatusBadRequest {
		t.Fatalf("bad page code=%d want 400", code)
	}
}
