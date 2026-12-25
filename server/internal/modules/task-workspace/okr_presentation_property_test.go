package taskworkspace

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
	"pgregory.net/rapid"
)

// TestRapidPresentationPaginationKeepsOneOrderedPopulation generates random row counts, kinds and column subsets
// and proves that host pagination partitions the canonical ordered population exactly once, every page passes the
// same 32 KiB static ContextView admission, and no row is duplicated, dropped or reordered between pages.
func TestRapidPresentationPaginationKeepsOneOrderedPopulation(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		spec := presentationFiveColumnSpec(presTestVersion)
		n := rapid.IntRange(1, 256).Draw(rt, "row_count")
		kind := rapid.SampledFrom([]okrwire.PresentationKind{
			okrwire.PresentationTable, okrwire.PresentationMatrixGrid, okrwire.PresentationChart,
		}).Draw(rt, "kind")

		allColumns := []okrwire.FactColumnID{"target", "platform", "stage", "pct", "score"}
		chosen := rapid.IntRange(1, len(allColumns)).Draw(rt, "column_count")
		// Pick a deterministic prefix subset so chart numeric references always exist for the chosen kind.
		columns := append([]okrwire.FactColumnID(nil), allColumns[:chosen]...)

		in := okrwire.PresentationSpec{SchemaVersion: presTestVersion, Kind: kind}
		switch kind {
		case okrwire.PresentationChart:
			numeric := []okrwire.FactColumnID{"pct", "score"}
			if chosen < 4 {
				columns = []okrwire.FactColumnID{"pct"}
			}
			seriesCount := rapid.IntRange(1, 2).Draw(rt, "series_count")
			for i := 0; i < seriesCount; i++ {
				in.Series = append(in.Series, okrwire.PresentationSeriesRef{Column: numeric[i]})
			}
		default:
			for _, column := range columns {
				in.Columns = append(in.Columns, okrwire.PresentationColumnRef{ID: column})
			}
		}

		rows := presentationRows(n)
		expected := okr.PresentationRowOrder(spec, in, rows)
		pageSize := okr.PresentationPageSize(kind)
		pages := (n + pageSize - 1) / pageSize

		var seen []string
		for page := 1; page <= pages; page++ {
			raw, total, gotSize, err := okr.ProjectPresentation(spec, in, rows, page)
			if err != nil {
				rt.Fatalf("page %d/%d: %v", page, pages, err)
			}
			if total != n || gotSize != pageSize {
				rt.Fatalf("page %d meta total=%d size=%d, want %d/%d", page, total, gotSize, n, pageSize)
			}
			if _, err := modapi.ParseReadOnlyContextView(raw); err != nil {
				rt.Fatalf("page %d failed static view admission: %v", page, err)
			}
			labels := presentationPageLabels(kind, raw)
			if page == pages {
				if len(labels) != n-(page-1)*pageSize {
					rt.Fatalf("last page %d has %d labels, want %d", page, len(labels), n-(page-1)*pageSize)
				}
			} else if len(labels) != pageSize {
				rt.Fatalf("page %d has %d labels, want %d", page, len(labels), pageSize)
			}
			seen = append(seen, labels...)
		}

		if len(seen) != n {
			rt.Fatalf("partitioned %d labels, want %d", len(seen), n)
		}
		for i, row := range expected {
			if seen[i] != string(row.Values["target"].ID) {
				rt.Fatalf("order mismatch at %d: got %q want %q", i, seen[i], row.Values["target"].ID)
			}
		}

		if _, _, _, err := okr.ProjectPresentation(spec, in, rows, pages+1); err == nil {
			rt.Fatalf("page %d beyond %d must be rejected", pages+1, pages)
		}
	})
}

func presentationPageLabels(kind okrwire.PresentationKind, raw []byte) []string {
	switch kind {
	case okrwire.PresentationMatrixGrid:
		labels, err := matrixLabelsRaw(raw)
		if err != nil {
			panic(err)
		}
		return labels
	case okrwire.PresentationTable:
		var decoded struct {
			Sections []struct {
				Items []struct {
					Rows [][]string `json:"rows"`
				} `json:"items"`
			} `json:"sections"`
		}
		if err := json.Unmarshal(raw, &decoded); err != nil {
			panic(err)
		}
		labels := make([]string, 0, len(decoded.Sections[0].Items[0].Rows))
		for _, row := range decoded.Sections[0].Items[0].Rows {
			labels = append(labels, row[0])
		}
		return labels
	case okrwire.PresentationChart:
		var decoded struct {
			Sections []struct {
				Items []struct {
					Series []struct {
						Points []struct {
							Label string `json:"label"`
						} `json:"points"`
					} `json:"series"`
				} `json:"items"`
			} `json:"sections"`
		}
		if err := json.Unmarshal(raw, &decoded); err != nil {
			panic(err)
		}
		points := decoded.Sections[0].Items[0].Series[0].Points
		labels := make([]string, 0, len(points))
		for _, point := range points {
			labels = append(labels, point.Label)
		}
		return labels
	}
	return nil
}
