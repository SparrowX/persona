package okr

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

func presentationTestSpec(version string, extraColumns ...okrwire.FactColumn) okrwire.FactSpec {
	columns := []okrwire.FactColumn{
		{ID: "target", Type: okrwire.FactColumnTypeID, Required: true},
		{ID: "platform", Type: okrwire.FactColumnEnum, Enum: []string{"ios", "android"}, Required: true},
		{ID: "stage", Type: okrwire.FactColumnEnum, Enum: []string{"planned", "active", "done"}},
		{ID: "pct", Type: okrwire.FactColumnNumber, Unit: "%"},
		{ID: "score", Type: okrwire.FactColumnNumber},
	}
	columns = append(columns, extraColumns...)
	return okrwire.FactSpec{
		Version:      version,
		RowKey:       "target",
		PopulationID: "all",
		Columns:      columns,
		Reductions: []okrwire.MetricReduction{
			{ID: "latency", Op: okrwire.MetricReductionCount},
		},
	}
}

func presentationTestRows(n int) []okrwire.FactRow {
	rows := make([]okrwire.FactRow, 0, n)
	for i := 0; i < n; i++ {
		pct := float64(i)
		values := map[okrwire.FactColumnID]okrwire.FactValue{
			"target":   {Kind: okrwire.FactValueID, ID: okrwire.FactCellID("row-" + strings.Repeat("0", 3-len(itoa(i))) + itoa(i))},
			"platform": {Kind: okrwire.FactValueEnum, Enum: "ios"},
			"stage":    {Kind: okrwire.FactValueEnum, Enum: []string{"planned", "active", "done"}[i%3]},
			"pct":      {Kind: okrwire.FactValueNumber, Number: &pct},
		}
		// Score has a reading on even rows and is explicitly missing on odd rows.
		if i%2 == 0 {
			score := float64(i * 2)
			values["score"] = okrwire.FactValue{Kind: okrwire.FactValueNumber, Number: &score}
		} else {
			values["score"] = okrwire.FactValue{Kind: okrwire.FactValueMissing}
		}
		rows = append(rows, okrwire.FactRow{Values: values})
	}
	return rows
}

func itoa(n int) string {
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

func tablePresentationSpec() okrwire.PresentationSpec {
	return okrwire.PresentationSpec{
		SchemaVersion: "pres-v1",
		Kind:          okrwire.PresentationTable,
		Title:         "Migration table",
		Columns: []okrwire.PresentationColumnRef{
			{ID: "target", Label: "Target"},
			{ID: "platform"},
			{ID: "stage"},
			{ID: "pct"},
		},
	}
}

func TestValidatePresentationSpecAcceptsConstrainedKinds(t *testing.T) {
	spec := presentationTestSpec("pres-v1")
	cases := []okrwire.PresentationSpec{
		tablePresentationSpec(),
		{
			SchemaVersion: "pres-v1", Kind: okrwire.PresentationMatrixGrid,
			Columns: []okrwire.PresentationColumnRef{{ID: "target"}, {ID: "stage"}},
		},
		{
			SchemaVersion: "pres-v1", Kind: okrwire.PresentationChart, ChartKind: "line",
			Series:  []okrwire.PresentationSeriesRef{{Column: "pct"}, {Column: "score", Label: "Score"}},
			GroupBy: ptrColumn("stage"), OrderBy: &okrwire.PresentationOrder{Column: "pct", Descending: true},
		},
	}
	for i, in := range cases {
		if err := ValidatePresentationSpec(spec, in); err != nil {
			t.Fatalf("case %d (%s): %v", i, in.Kind, err)
		}
	}
}

func ptrColumn(id okrwire.FactColumnID) *okrwire.FactColumnID { return &id }

func TestValidatePresentationSpecRejectsReferencesAndFreePayloads(t *testing.T) {
	spec := presentationTestSpec("pres-v1")
	cases := []struct {
		name string
		in   okrwire.PresentationSpec
	}{
		{"unknown column", okrwire.PresentationSpec{SchemaVersion: "pres-v1", Kind: okrwire.PresentationTable, Columns: []okrwire.PresentationColumnRef{{ID: "nope"}}}},
		{"wrong version", okrwire.PresentationSpec{SchemaVersion: "other", Kind: okrwire.PresentationTable, Columns: []okrwire.PresentationColumnRef{{ID: "target"}}}},
		{"series on table", okrwire.PresentationSpec{SchemaVersion: "pres-v1", Kind: okrwire.PresentationTable, Series: []okrwire.PresentationSeriesRef{{Column: "pct"}}}},
		{"columns on chart", okrwire.PresentationSpec{SchemaVersion: "pres-v1", Kind: okrwire.PresentationChart, Columns: []okrwire.PresentationColumnRef{{ID: "pct"}}, Series: []okrwire.PresentationSeriesRef{{Column: "pct"}}}},
		{"chart needs series", okrwire.PresentationSpec{SchemaVersion: "pres-v1", Kind: okrwire.PresentationChart}},
		{"chart series must be numeric", okrwire.PresentationSpec{SchemaVersion: "pres-v1", Kind: okrwire.PresentationChart, Series: []okrwire.PresentationSeriesRef{{Column: "stage"}}}},
		{"bad chart kind", okrwire.PresentationSpec{SchemaVersion: "pres-v1", Kind: okrwire.PresentationChart, ChartKind: "bar3d", Series: []okrwire.PresentationSeriesRef{{Column: "pct"}}}},
		{"unknown group by", okrwire.PresentationSpec{SchemaVersion: "pres-v1", Kind: okrwire.PresentationTable, Columns: []okrwire.PresentationColumnRef{{ID: "target"}}, GroupBy: ptrColumn("missing")}},
		{"unknown order", okrwire.PresentationSpec{SchemaVersion: "pres-v1", Kind: okrwire.PresentationTable, Columns: []okrwire.PresentationColumnRef{{ID: "target"}}, OrderBy: &okrwire.PresentationOrder{Column: "missing"}}},
		{"duplicate column", okrwire.PresentationSpec{SchemaVersion: "pres-v1", Kind: okrwire.PresentationTable, Columns: []okrwire.PresentationColumnRef{{ID: "target"}, {ID: "target"}}}},
		{"markup title", okrwire.PresentationSpec{SchemaVersion: "pres-v1", Kind: okrwire.PresentationTable, Title: "<script>x</script>", Columns: []okrwire.PresentationColumnRef{{ID: "target"}}}},
		{"expression label", okrwire.PresentationSpec{SchemaVersion: "pres-v1", Kind: okrwire.PresentationTable, Columns: []okrwire.PresentationColumnRef{{ID: "target", Label: "$expr(a)"}}}},
		{"control char", okrwire.PresentationSpec{SchemaVersion: "pres-v1", Kind: okrwire.PresentationTable, Columns: []okrwire.PresentationColumnRef{{ID: "target", Label: "a\x00b"}}}},
		{"too long title", func() okrwire.PresentationSpec {
			long := strings.Repeat("x", 81)
			return okrwire.PresentationSpec{SchemaVersion: "pres-v1", Kind: okrwire.PresentationTable, Title: long, Columns: []okrwire.PresentationColumnRef{{ID: "target"}}}
		}()},
		{"unknown kind", okrwire.PresentationSpec{SchemaVersion: "pres-v1", Kind: "canvas", Columns: []okrwire.PresentationColumnRef{{ID: "target"}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidatePresentationSpec(spec, tc.in); err == nil {
				t.Fatalf("expected validation error for %+v", tc.in)
			}
		})
	}
}

func TestProjectPresentationMatrixPaginatesAndOrders(t *testing.T) {
	spec := presentationTestSpec("pres-v1")
	in := okrwire.PresentationSpec{
		SchemaVersion: "pres-v1", Kind: okrwire.PresentationMatrixGrid,
		Columns: []okrwire.PresentationColumnRef{{ID: "target"}, {ID: "stage"}, {ID: "pct"}},
	}
	rows := presentationTestRows(144)
	expected := PresentationRowOrder(spec, in, rows)

	seen := make([]string, 0, 144)
	for page := 1; page <= 9; page++ {
		raw, total, pageSize, err := ProjectPresentation(spec, in, rows, page)
		if err != nil {
			t.Fatalf("page %d: %v", page, err)
		}
		if total != 144 || pageSize != PresentationMatrixPageRows {
			t.Fatalf("page %d total=%d size=%d", page, total, pageSize)
		}
		var view struct {
			Sections []struct {
				Items []struct {
					Type      string   `json:"type"`
					Columns   int      `json:"columns"`
					RowLabels []string `json:"row_labels"`
					ColLabels []string `json:"col_labels"`
					Cells     []struct {
						Label string `json:"label"`
					} `json:"cells"`
				} `json:"items"`
			} `json:"sections"`
			Fallback string `json:"fallback"`
		}
		if err := json.Unmarshal(raw, &view); err != nil {
			t.Fatal(err)
		}
		if len(view.Sections) != 1 || len(view.Sections[0].Items) != 1 {
			t.Fatalf("page %d sections/items shape wrong: %+v", page, view.Sections)
		}
		component := view.Sections[0].Items[0]
		if component.Type != "matrix_grid" || component.Columns != 3 || len(component.ColLabels) != 3 {
			t.Fatalf("page %d matrix shape: %+v", page, component)
		}
		wantRows := 16
		if page == 9 {
			wantRows = 16
		}
		if len(component.RowLabels) != wantRows || len(component.Cells) != wantRows*3 {
			t.Fatalf("page %d rows=%d cells=%d", page, len(component.RowLabels), len(component.Cells))
		}
		if view.Fallback == "" || len([]rune(view.Fallback)) > 2000 {
			t.Fatalf("fallback invalid: %d runes", len([]rune(view.Fallback)))
		}
		seen = append(seen, component.RowLabels...)
	}
	if len(seen) != 144 {
		t.Fatalf("saw %d labels across pages, want 144", len(seen))
	}
	for i, row := range expected {
		if seen[i] != string(row.Values["target"].ID) {
			t.Fatalf("page order mismatch at %d: got %q want %q", i, seen[i], row.Values["target"].ID)
		}
	}

	if _, _, _, err := ProjectPresentation(spec, in, rows, 10); err == nil {
		t.Fatal("page 10 must be out of range")
	}
}

func TestProjectPresentationTableUses100RowPages(t *testing.T) {
	spec := presentationTestSpec("pres-v1")
	in := tablePresentationSpec()
	rows := presentationTestRows(144)
	var gotRows []string
	for page := 1; page <= 2; page++ {
		raw, total, pageSize, err := ProjectPresentation(spec, in, rows, page)
		if err != nil {
			t.Fatal(err)
		}
		if total != 144 || pageSize != PresentationTablePageRows {
			t.Fatalf("page %d meta total=%d size=%d", page, total, pageSize)
		}
		var view struct {
			Sections []struct {
				Items []struct {
					Type    string     `json:"type"`
					Columns []struct{} `json:"columns"`
					Rows    [][]string `json:"rows"`
				} `json:"items"`
			} `json:"sections"`
		}
		if err := json.Unmarshal(raw, &view); err != nil {
			t.Fatal(err)
		}
		item := view.Sections[0].Items[0]
		if item.Type != "table" {
			t.Fatalf("type = %q", item.Type)
		}
		want := 100
		if page == 2 {
			want = 44
		}
		if len(item.Rows) != want || len(item.Columns) != 4 {
			t.Fatalf("page %d rows=%d columns=%d", page, len(item.Rows), len(item.Columns))
		}
		for _, row := range item.Rows {
			gotRows = append(gotRows, row[0])
		}
	}
	if len(gotRows) != 144 {
		t.Fatalf("total rows %d", len(gotRows))
	}
}

func TestProjectPresentationChartPagesAtPointCapAndMarksMissing(t *testing.T) {
	spec := presentationTestSpec("pres-v1")
	in := okrwire.PresentationSpec{
		SchemaVersion: "pres-v1", Kind: okrwire.PresentationChart, ChartKind: "line",
		Series: []okrwire.PresentationSeriesRef{{Column: "pct"}, {Column: "score"}},
	}
	rows := presentationTestRows(144)
	pageCounts := map[int]int{1: 120, 2: 24}
	for page := 1; page <= 2; page++ {
		wantPoints := pageCounts[page]
		start := (page - 1) * PresentationChartPageRows
		raw, total, pageSize, err := ProjectPresentation(spec, in, rows, page)
		if err != nil {
			t.Fatal(err)
		}
		if total != 144 || pageSize != PresentationChartPageRows {
			t.Fatalf("page %d meta %d/%d", page, total, pageSize)
		}
		var view struct {
			Sections []struct {
				Items []struct {
					Type   string `json:"type"`
					Kind   string `json:"kind"`
					Series []struct {
						Name   string `json:"name"`
						Points []struct {
							Label   string  `json:"label"`
							Value   float64 `json:"value"`
							Missing bool    `json:"missing"`
						} `json:"points"`
					} `json:"series"`
				} `json:"items"`
			} `json:"sections"`
		}
		if err := json.Unmarshal(raw, &view); err != nil {
			t.Fatal(err)
		}
		item := view.Sections[0].Items[0]
		if item.Type != "chart" || item.Kind != "line" || len(item.Series) != 2 {
			t.Fatalf("chart shape %+v", item)
		}
		for _, series := range item.Series {
			if len(series.Points) != wantPoints {
				t.Fatalf("page %d series %q points=%d want %d", page, series.Name, len(series.Points), wantPoints)
			}
		}
		// Score has explicit gaps on odd rows: missing points carry missing=true and zero, while measured rows
		// keep their value and are never zero-filled.
		missing := 0
		for i, point := range item.Series[1].Points {
			global := start + i
			if global%2 == 1 {
				if !point.Missing || point.Value != 0 {
					t.Fatalf("score row %d = %+v, want missing gap", global, point)
				}
				missing++
			} else if point.Missing || point.Value != float64(global*2) {
				t.Fatalf("score row %d = %+v, want %v", global, point, float64(global*2))
			}
		}
		if missing == 0 {
			t.Fatal("expected explicit missing score points")
		}
	}
}

func TestProjectChartOmitsAllMissingSeriesAndReportsNoReadings(t *testing.T) {
	spec := presentationTestSpec("pres-v1")
	in := okrwire.PresentationSpec{
		SchemaVersion: "pres-v1", Kind: okrwire.PresentationChart,
		Series: []okrwire.PresentationSeriesRef{{Column: "score"}},
	}
	rows := []okrwire.FactRow{{Values: map[okrwire.FactColumnID]okrwire.FactValue{
		"target": {Kind: okrwire.FactValueID, ID: "r1"},
		"score":  {Kind: okrwire.FactValueMissing},
	}}}
	if _, _, _, err := ProjectPresentation(spec, in, rows, 1); !errors.Is(err, ErrPresentationNoReadings) {
		t.Fatalf("err = %v, want ErrPresentationNoReadings", err)
	}
}

func TestPresentationOrderGroupAndNumericSort(t *testing.T) {
	spec := presentationTestSpec("pres-v1")
	rows := []okrwire.FactRow{
		{Values: map[okrwire.FactColumnID]okrwire.FactValue{
			"target": {Kind: okrwire.FactValueID, ID: "b"}, "stage": {Kind: okrwire.FactValueEnum, Enum: "done"},
			"pct": {Kind: okrwire.FactValueNumber, Number: floatPtr(30)},
		}},
		{Values: map[okrwire.FactColumnID]okrwire.FactValue{
			"target": {Kind: okrwire.FactValueID, ID: "a"}, "stage": {Kind: okrwire.FactValueEnum, Enum: "active"},
			"pct": {Kind: okrwire.FactValueNumber, Number: floatPtr(10)},
		}},
		{Values: map[okrwire.FactColumnID]okrwire.FactValue{
			"target": {Kind: okrwire.FactValueID, ID: "c"}, "stage": {Kind: okrwire.FactValueEnum, Enum: "active"},
			"pct": {Kind: okrwire.FactValueNumber, Number: floatPtr(20)},
		}},
	}
	in := okrwire.PresentationSpec{
		SchemaVersion: "pres-v1", Kind: okrwire.PresentationTable,
		Columns: []okrwire.PresentationColumnRef{{ID: "target"}, {ID: "stage"}, {ID: "pct"}},
		GroupBy: ptrColumn("stage"), OrderBy: &okrwire.PresentationOrder{Column: "pct", Descending: true},
	}
	ordered := PresentationRowOrder(spec, in, rows)
	got := []string{}
	for _, row := range ordered {
		got = append(got, string(row.Values["target"].ID))
	}
	// Group "active" before "done" lexically; inside active, descending pct puts c(20) before a(10).
	want := []string{"c", "a", "b"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("order = %v, want %v", got, want)
	}
}

func presentationWideSpec(columnCount int) okrwire.FactSpec {
	spec := presentationTestSpec("pres-v1")
	for len(spec.Columns) < columnCount {
		id := okrwire.FactColumnID(fmt.Sprintf("metric-%d", len(spec.Columns)))
		spec.Columns = append(spec.Columns, okrwire.FactColumn{ID: id, Type: okrwire.FactColumnNumber})
	}
	return spec
}

func presentationColumnRefs(spec okrwire.FactSpec, count int) []okrwire.PresentationColumnRef {
	refs := make([]okrwire.PresentationColumnRef, 0, count)
	for i := 0; i < count; i++ {
		refs = append(refs, okrwire.PresentationColumnRef{ID: spec.Columns[i].ID})
	}
	return refs
}

func TestPresentationTableColumnLimitMatchesWireSchema(t *testing.T) {
	spec := presentationWideSpec(16)
	rows := presentationTestRows(1)
	for _, tc := range []struct {
		name      string
		kind      okrwire.PresentationKind
		columns   int
		wantErr   bool
		wantCount int
	}{
		{name: "table eight columns accepted", kind: okrwire.PresentationTable, columns: 8, wantCount: 8},
		{name: "table nine columns rejected", kind: okrwire.PresentationTable, columns: 9, wantErr: true},
		{name: "table sixteen columns rejected", kind: okrwire.PresentationTable, columns: 16, wantErr: true},
		{name: "matrix sixteen columns accepted", kind: okrwire.PresentationMatrixGrid, columns: 16, wantCount: 16},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := okrwire.PresentationSpec{
				SchemaVersion: "pres-v1",
				Kind:          tc.kind,
				Columns:       presentationColumnRefs(spec, tc.columns),
			}
			raw, _, _, err := ProjectPresentation(spec, in, rows, 1)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected column limit error for %d columns", tc.columns)
				}
				return
			}
			if err != nil {
				t.Fatalf("project %s: %v", tc.kind, err)
			}
			if _, err := modapi.ParseReadOnlyContextView(raw); err != nil {
				t.Fatalf("projected %s failed wire validation: %v", tc.kind, err)
			}
			if tc.kind == okrwire.PresentationTable {
				var view struct {
					Sections []struct {
						Items []struct {
							Type    string     `json:"type"`
							Columns []struct{} `json:"columns"`
						} `json:"items"`
					} `json:"sections"`
				}
				if err := json.Unmarshal(raw, &view); err != nil {
					t.Fatal(err)
				}
				item := view.Sections[0].Items[0]
				if len(item.Columns) != tc.wantCount {
					t.Fatalf("table columns = %d, want %d", len(item.Columns), tc.wantCount)
				}
			}
			if tc.kind == okrwire.PresentationMatrixGrid {
				var view struct {
					Sections []struct {
						Items []struct {
							Type    string `json:"type"`
							Columns int    `json:"columns"`
						} `json:"items"`
					} `json:"sections"`
				}
				if err := json.Unmarshal(raw, &view); err != nil {
					t.Fatal(err)
				}
				if item := view.Sections[0].Items[0]; item.Columns != tc.wantCount {
					t.Fatalf("matrix columns = %d, want %d", item.Columns, tc.wantCount)
				}
			}
		})
	}
}

func TestProjectPresentationRejectsOverflowPageBeforeSlice(t *testing.T) {
	spec := presentationTestSpec("pres-v1")
	rows := presentationTestRows(1)
	for _, kind := range []okrwire.PresentationKind{
		okrwire.PresentationTable,
		okrwire.PresentationMatrixGrid,
		okrwire.PresentationChart,
	} {
		in := okrwire.PresentationSpec{SchemaVersion: "pres-v1", Kind: kind}
		if kind == okrwire.PresentationChart {
			in.Series = []okrwire.PresentationSeriesRef{{Column: "pct"}}
		} else {
			in.Columns = []okrwire.PresentationColumnRef{{ID: "target"}, {ID: "pct"}}
		}
		_, total, pageSize, err := ProjectPresentation(spec, in, rows, math.MaxInt)
		if err == nil || !strings.Contains(err.Error(), "out of range") {
			t.Fatalf("%s overflow page total=%d size=%d err=%v", kind, total, pageSize, err)
		}
	}
}

func TestProjectChartBoundsAndDisambiguatesLabels(t *testing.T) {
	spec := presentationTestSpec("pres-v1")
	longASCII1 := strings.Repeat("a", 128)
	longASCII2 := strings.Repeat("a", 40) + "b" + strings.Repeat("c", 87)
	longRune := strings.Repeat("界", 128)
	rows := []okrwire.FactRow{
		{Values: map[okrwire.FactColumnID]okrwire.FactValue{
			"target": {Kind: okrwire.FactValueID, ID: okrwire.FactCellID(longASCII1)},
			"pct":    {Kind: okrwire.FactValueNumber, Number: floatPtr(1)},
			"score":  {Kind: okrwire.FactValueNumber, Number: floatPtr(2)},
		}},
		{Values: map[okrwire.FactColumnID]okrwire.FactValue{
			"target": {Kind: okrwire.FactValueID, ID: okrwire.FactCellID(longASCII2)},
			"pct":    {Kind: okrwire.FactValueNumber, Number: floatPtr(3)},
			"score":  {Kind: okrwire.FactValueNumber, Number: floatPtr(4)},
		}},
		{Values: map[okrwire.FactColumnID]okrwire.FactValue{
			"target": {Kind: okrwire.FactValueID, ID: okrwire.FactCellID(longRune)},
			"pct":    {Kind: okrwire.FactValueNumber, Number: floatPtr(5)},
			"score":  {Kind: okrwire.FactValueNumber, Number: floatPtr(6)},
		}},
	}
	in := okrwire.PresentationSpec{
		SchemaVersion: "pres-v1",
		Kind:          okrwire.PresentationChart,
		Series: []okrwire.PresentationSeriesRef{
			{Column: "pct", Label: strings.Repeat("s", 64)},
			{Column: "score", Label: strings.Repeat("s", 40) + "d" + strings.Repeat("x", 23)},
		},
	}
	raw, _, _, err := ProjectPresentation(spec, in, rows, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := modapi.ParseReadOnlyContextView(raw); err != nil {
		t.Fatalf("long chart labels failed wire validation: %v", err)
	}

	var view struct {
		Sections []struct {
			Items []struct {
				Series []struct {
					Name   string `json:"name"`
					Points []struct {
						Label string `json:"label"`
					} `json:"points"`
				} `json:"series"`
			} `json:"items"`
		} `json:"sections"`
	}
	if err := json.Unmarshal(raw, &view); err != nil {
		t.Fatal(err)
	}
	series := view.Sections[0].Items[0].Series
	if len(series) != 2 {
		t.Fatalf("series = %d, want 2", len(series))
	}
	names := map[string]bool{}
	for _, item := range series {
		if n := len([]rune(item.Name)); n > presentationChartLabelMax {
			t.Fatalf("series name %d runes: %q", n, item.Name)
		}
		if names[item.Name] {
			t.Fatalf("duplicate series name after truncation: %q", item.Name)
		}
		names[item.Name] = true
		labels := map[string]bool{}
		for _, point := range item.Points {
			if n := len([]rune(point.Label)); n > presentationChartLabelMax {
				t.Fatalf("point label %d runes: %q", n, point.Label)
			}
			if labels[point.Label] {
				t.Fatalf("duplicate point label after truncation: %q", point.Label)
			}
			labels[point.Label] = true
		}
	}
}
