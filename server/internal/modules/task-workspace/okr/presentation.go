package okr

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

// ErrPresentationNoReadings means every referenced chart series has only missing cells on the page. The wire
// chart component requires at least one read point per series, so the host degrades to the scalar board instead of
// emitting an invalid all-gap chart.
var ErrPresentationNoReadings = errors.New("okr: chart has no measured readings on this page")

// Presentation page capacities are host-managed, not lead-selected. The matrix limit matches the wire
// matrix_grid cell budget (16 columns × 16 rows = 256 cells); table pages stay comfortably inside the 32 KiB
// ContextView byte limit at 5+ columns; chart points are capped by the wire chart limit (PointsMost = 120).
const (
	PresentationTablePageRows  = 100
	PresentationMatrixPageRows = 16
	PresentationChartPageRows  = 120

	PresentationMaxColumns      = 16
	PresentationTableMaxColumns = 8
	PresentationMaxSeries       = 4
	presentationTitleMax        = 80
	presentationLabelMax        = 64
	presentationChartLabelMax   = 40
)

// PresentationPageSize returns the host page capacity for a layout kind.
func PresentationPageSize(kind okrwire.PresentationKind) int {
	switch kind {
	case okrwire.PresentationMatrixGrid:
		return PresentationMatrixPageRows
	case okrwire.PresentationChart:
		return PresentationChartPageRows
	default:
		return PresentationTablePageRows
	}
}

// ValidatePresentationSpec checks a lead-authored layout against its versioned FactSpec. Every reference must
// name a declared column; static text is bounded plain text. No literal cells, actions, HTML or expressions are
// accepted because the spec has no field for them and unknown fields are rejected by strict decoding.
func ValidatePresentationSpec(spec okrwire.FactSpec, in okrwire.PresentationSpec) error {
	if err := ValidateFactSpec(spec); err != nil {
		return err
	}
	if in.SchemaVersion != spec.Version {
		return fmt.Errorf("okr: presentation schema_version %q does not match fact spec version %q", in.SchemaVersion, spec.Version)
	}
	if err := validatePresentationText("title", in.Title, presentationTitleMax); err != nil {
		return err
	}
	columns := make(map[okrwire.FactColumnID]okrwire.FactColumn, len(spec.Columns))
	for _, column := range spec.Columns {
		columns[column.ID] = column
	}

	switch in.Kind {
	case okrwire.PresentationTable, okrwire.PresentationMatrixGrid:
		if len(in.Series) != 0 {
			return fmt.Errorf("okr: %s layouts reference columns, not series", in.Kind)
		}
		if len(in.Columns) == 0 {
			return fmt.Errorf("okr: %s presentation needs at least one column", in.Kind)
		}
		maxColumns := PresentationMaxColumns
		if in.Kind == okrwire.PresentationTable {
			maxColumns = PresentationTableMaxColumns
		}
		if len(in.Columns) > maxColumns {
			return fmt.Errorf("okr: %s presentation references at most %d columns", in.Kind, maxColumns)
		}
		seen := map[okrwire.FactColumnID]struct{}{}
		for i, ref := range in.Columns {
			column, ok := columns[ref.ID]
			if !ok {
				return fmt.Errorf("okr: presentation column %d references unknown fact column %q", i, ref.ID)
			}
			if _, dup := seen[ref.ID]; dup {
				return fmt.Errorf("okr: presentation column %q is referenced more than once", ref.ID)
			}
			seen[ref.ID] = struct{}{}
			if err := validatePresentationText("column label", ref.Label, presentationLabelMax); err != nil {
				return err
			}
			_ = column
		}
	case okrwire.PresentationChart:
		if len(in.Columns) != 0 {
			return fmt.Errorf("okr: chart layouts use series references, not columns")
		}
		if len(in.Series) == 0 {
			return fmt.Errorf("okr: chart presentation needs at least one series")
		}
		if len(in.Series) > PresentationMaxSeries {
			return fmt.Errorf("okr: chart has at most %d series", PresentationMaxSeries)
		}
		seen := map[okrwire.FactColumnID]struct{}{}
		for i, series := range in.Series {
			column, ok := columns[series.Column]
			if !ok {
				return fmt.Errorf("okr: chart series %d references unknown fact column %q", i, series.Column)
			}
			if column.Type != okrwire.FactColumnNumber {
				return fmt.Errorf("okr: chart series %q must reference a number column", series.Column)
			}
			if _, dup := seen[series.Column]; dup {
				return fmt.Errorf("okr: chart series column %q is referenced more than once", series.Column)
			}
			seen[series.Column] = struct{}{}
			if err := validatePresentationText("series label", series.Label, presentationLabelMax); err != nil {
				return err
			}
		}
		switch in.ChartKind {
		case "", "bar", "line", "area":
		default:
			return fmt.Errorf("okr: unsupported chart_kind %q; use bar, line or area", in.ChartKind)
		}
	default:
		return fmt.Errorf("okr: unsupported presentation kind %q", in.Kind)
	}

	if in.GroupBy != nil {
		if _, ok := columns[*in.GroupBy]; !ok {
			return fmt.Errorf("okr: group_by references unknown fact column %q", *in.GroupBy)
		}
	}
	if in.OrderBy != nil {
		if _, ok := columns[in.OrderBy.Column]; !ok {
			return fmt.Errorf("okr: order_by references unknown fact column %q", in.OrderBy.Column)
		}
	}
	return nil
}

// validatePresentationText rejects markup-like and control content. The projection only ever places text into
// static display components, but rejecting these characters keeps the lead boundary explicit.
func validatePresentationText(field, value string, maxRunes int) error {
	if value == "" {
		return nil
	}
	if n := len([]rune(value)); n > maxRunes {
		return fmt.Errorf("okr: %s must be at most %d characters", field, maxRunes)
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return fmt.Errorf("okr: %s must not contain control characters", field)
		}
	}
	if strings.Contains(value, "<") || strings.Contains(value, ">") || strings.Contains(strings.ToLower(value), "$expr") {
		return fmt.Errorf("okr: %s must be plain static text without markup or expressions", field)
	}
	return nil
}

// PresentationRowOrder returns the fact rows in the deterministic order the projection pages by: group value,
// optional order column, then canonical row key. The same order is used for every page of one snapshot.
func PresentationRowOrder(spec okrwire.FactSpec, in okrwire.PresentationSpec, rows []okrwire.FactRow) []okrwire.FactRow {
	ordered := append([]okrwire.FactRow(nil), rows...)
	sort.SliceStable(ordered, func(i, j int) bool {
		a, b := ordered[i], ordered[j]
		if in.GroupBy != nil {
			cmp := compareFactCell(spec, *in.GroupBy, a, b)
			if cmp != 0 {
				return cmp < 0
			}
		}
		if in.OrderBy != nil {
			cmp := compareFactCell(spec, in.OrderBy.Column, a, b)
			if cmp != 0 {
				if in.OrderBy.Descending {
					return cmp > 0
				}
				return cmp < 0
			}
		}
		return factRowKey(spec, a) < factRowKey(spec, b)
	})
	return ordered
}

func factRowKey(spec okrwire.FactSpec, row okrwire.FactRow) string {
	if cell, ok := row.Values[spec.RowKey]; ok && cell.Kind == okrwire.FactValueID {
		return string(cell.ID)
	}
	return string(rowKeyValue(spec, row))
}

// compareFactCell compares two rows on one declared column. Missing cells sort after present values; numeric
// columns compare numerically and every other scalar by its canonical display token.
func compareFactCell(spec okrwire.FactSpec, columnID okrwire.FactColumnID, a, b okrwire.FactRow) int {
	var column okrwire.FactColumn
	for _, c := range spec.Columns {
		if c.ID == columnID {
			column = c
			break
		}
	}
	va, oa := a.Values[columnID]
	vb, ob := b.Values[columnID]
	ma := !oa || va.Kind == okrwire.FactValueMissing
	mb := !ob || vb.Kind == okrwire.FactValueMissing
	if ma != mb {
		if ma {
			return 1
		}
		return -1
	}
	if ma {
		return 0
	}
	if column.Type == okrwire.FactColumnNumber && va.Kind == okrwire.FactValueNumber && vb.Kind == okrwire.FactValueNumber {
		switch {
		case *va.Number < *vb.Number:
			return -1
		case *va.Number > *vb.Number:
			return 1
		default:
			return 0
		}
	}
	ta, tb := factCellToken(va), factCellToken(vb)
	return strings.Compare(ta, tb)
}

func factCellToken(value okrwire.FactValue) string {
	switch value.Kind {
	case okrwire.FactValueBool:
		return strconv.FormatBool(value.Bool)
	case okrwire.FactValueNumber:
		if value.Number != nil {
			return formatFactNumber(*value.Number)
		}
	case okrwire.FactValueEnum:
		return value.Enum
	case okrwire.FactValueID:
		return string(value.ID)
	}
	return ""
}

func formatFactNumber(value float64) string {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return "—"
	}
	return strconv.FormatFloat(value, 'f', -1, 64)
}

// factCellText is the display text the server derives for one referenced cell. Missing values render as an
// explicit dash, never as zero or an empty identifier.
func factCellText(value okrwire.FactValue) string {
	switch value.Kind {
	case okrwire.FactValueBool:
		if value.Bool {
			return "true"
		}
		return "false"
	case okrwire.FactValueNumber:
		if value.Number != nil {
			return formatFactNumber(*value.Number)
		}
	case okrwire.FactValueEnum:
		return value.Enum
	case okrwire.FactValueID:
		return string(value.ID)
	case okrwire.FactValueMissing:
		return "—"
	}
	return "—"
}

// ProjectPresentation builds the static ContextView JSON for one page of the ordered snapshot rows. It returns
// the page's total row count and host page size; the caller validates the bytes with the narrow modapi adapter and
// enforces the 32 KiB limit before serving.
func ProjectPresentation(spec okrwire.FactSpec, in okrwire.PresentationSpec, rows []okrwire.FactRow, page int) (raw []byte, total, pageSize int, err error) {
	if err := ValidatePresentationSpec(spec, in); err != nil {
		return nil, 0, 0, err
	}
	ordered := PresentationRowOrder(spec, in, rows)
	pageSize = PresentationPageSize(in.Kind)
	total = len(ordered)
	if page < 1 {
		page = 1
	}
	if total <= 0 {
		return nil, total, pageSize, fmt.Errorf("okr: presentation page %d is out of range for %d rows", page, total)
	}
	// Bound the page before multiplying: an extreme positive page must produce
	// the normal range error instead of wrapping the offset into a negative index.
	maxPage := (total-1)/pageSize + 1
	if page > maxPage {
		return nil, total, pageSize, fmt.Errorf("okr: presentation page %d is out of range for %d rows", page, total)
	}
	start := (page - 1) * pageSize
	end := start + pageSize
	if end > total {
		end = total
	}
	pageRows := ordered[start:end]

	var component map[string]any
	switch in.Kind {
	case okrwire.PresentationTable:
		component = projectTable(spec, in, pageRows)
	case okrwire.PresentationMatrixGrid:
		component = projectMatrix(spec, in, pageRows)
	case okrwire.PresentationChart:
		component, err = projectChart(spec, in, pageRows)
		if err != nil {
			return nil, total, pageSize, err
		}
	default:
		return nil, total, pageSize, fmt.Errorf("okr: unsupported presentation kind %q", in.Kind)
	}

	title := in.Title
	if title == "" {
		title = "OKR facts"
	}
	fallback := presentationFallback(spec, in, pageRows, start, end, total)
	view := map[string]any{
		"title":    title,
		"fallback": fallback,
		"sections": []map[string]any{{
			"key":   "facts",
			"title": title,
			"items": []any{component},
		}},
	}
	raw, err = json.Marshal(view)
	if err != nil {
		return nil, total, pageSize, fmt.Errorf("okr: encode presentation view: %w", err)
	}
	return raw, total, pageSize, nil
}

func columnHeader(spec okrwire.FactSpec, ref okrwire.PresentationColumnRef) string {
	header := ref.Label
	if header == "" {
		header = string(ref.ID)
	}
	for _, column := range spec.Columns {
		if column.ID == ref.ID && column.Unit != "" {
			header += " (" + column.Unit + ")"
			break
		}
	}
	return header
}

func projectTable(spec okrwire.FactSpec, in okrwire.PresentationSpec, rows []okrwire.FactRow) map[string]any {
	columns := make([]map[string]string, 0, len(in.Columns))
	for _, ref := range in.Columns {
		columns = append(columns, map[string]string{"title": columnHeader(spec, ref)})
	}
	tableRows := make([][]string, 0, len(rows))
	for _, row := range rows {
		cells := make([]string, 0, len(in.Columns))
		for _, ref := range in.Columns {
			cells = append(cells, factCellText(row.Values[ref.ID]))
		}
		tableRows = append(tableRows, cells)
	}
	return map[string]any{
		"type":    "table",
		"title":   in.Title,
		"columns": columns,
		"rows":    tableRows,
	}
}

func projectMatrix(spec okrwire.FactSpec, in okrwire.PresentationSpec, rows []okrwire.FactRow) map[string]any {
	colLabels := make([]string, 0, len(in.Columns))
	for _, ref := range in.Columns {
		colLabels = append(colLabels, columnHeader(spec, ref))
	}
	rowLabels := make([]string, 0, len(rows))
	cells := make([]map[string]string, 0, len(rows)*len(in.Columns))
	for _, row := range rows {
		rowLabels = append(rowLabels, factRowKey(spec, row))
		for _, ref := range in.Columns {
			cells = append(cells, map[string]string{"label": factCellText(row.Values[ref.ID])})
		}
	}
	return map[string]any{
		"type":       "matrix_grid",
		"title":      in.Title,
		"columns":    len(in.Columns),
		"row_labels": rowLabels,
		"col_labels": colLabels,
		"cells":      cells,
	}
}

func projectChart(spec okrwire.FactSpec, in okrwire.PresentationSpec, rows []okrwire.FactRow) (map[string]any, error) {
	kind := in.ChartKind
	if kind == "" {
		kind = "bar"
	}
	rawSeriesNames := make([]string, 0, len(in.Series))
	for _, ref := range in.Series {
		name := ref.Label
		if name == "" {
			name = string(ref.Column)
		}
		rawSeriesNames = append(rawSeriesNames, name)
	}
	seriesNames := uniquePresentationLabels(rawSeriesNames, presentationChartLabelMax)
	rowKeys := make([]string, 0, len(rows))
	for _, row := range rows {
		rowKeys = append(rowKeys, factRowKey(spec, row))
	}
	pointLabels := uniquePresentationLabels(rowKeys, presentationChartLabelMax)

	series := make([]map[string]any, 0, len(in.Series))
	for seriesIndex, ref := range in.Series {
		name := seriesNames[seriesIndex]
		points := make([]map[string]any, 0, len(rows))
		hasReading := false
		for rowIndex, row := range rows {
			label := pointLabels[rowIndex]
			value, present := factNumeric(row.Values[ref.Column])
			point := map[string]any{"label": label}
			if present {
				hasReading = true
				point["value"] = value
			} else {
				// Missing is an explicit gap, never a zero.
				point["value"] = 0
				point["missing"] = true
			}
			points = append(points, point)
		}
		// The wire rejects a series with no reading on the rendered page; an all-missing series is omitted from
		// this page rather than invented as zeros. Other series and the shared row order still render.
		if !hasReading {
			continue
		}
		series = append(series, map[string]any{"name": name, "points": points})
	}
	if len(series) == 0 {
		return nil, ErrPresentationNoReadings
	}
	return map[string]any{
		"type":   "chart",
		"kind":   kind,
		"title":  in.Title,
		"series": series,
	}, nil
}

// uniquePresentationLabels bounds labels to the wire's rune limit and makes
// truncation collisions deterministic. The disambiguation suffix is counted
// from the label's truncated base, so the same input always yields the same
// labels and no suffix can itself exceed the limit.
func uniquePresentationLabels(labels []string, maxRunes int) []string {
	if maxRunes <= 0 {
		return nil
	}
	used := make(map[string]struct{}, len(labels))
	baseCount := make(map[string]int, len(labels))
	out := make([]string, len(labels))
	for i, label := range labels {
		base := truncatePresentationLabel(label, maxRunes)
		occurrence := baseCount[base] + 1
		baseCount[base] = occurrence
		candidate := base
		if _, collision := used[candidate]; collision {
			for {
				suffix := fmt.Sprintf("~%d", occurrence)
				candidate = truncatePresentationLabel(label, maxRunes-len([]rune(suffix))) + suffix
				if _, exists := used[candidate]; !exists {
					break
				}
				occurrence++
				baseCount[base] = occurrence
			}
		}
		used[candidate] = struct{}{}
		out[i] = candidate
	}
	return out
}

func truncatePresentationLabel(value string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(value)
	if len(runes) <= maxRunes {
		return value
	}
	return string(runes[:maxRunes])
}

func factNumeric(value okrwire.FactValue) (float64, bool) {
	if value.Kind == okrwire.FactValueNumber && value.Number != nil &&
		!math.IsNaN(*value.Number) && !math.IsInf(*value.Number, 0) {
		return *value.Number, true
	}
	return 0, false
}

// presentationFallback is the required plain-text summary. It names the range and a few rows so the view remains
// readable to clients that cannot render the component; it is bounded well below the wire string limit.
func presentationFallback(spec okrwire.FactSpec, in okrwire.PresentationSpec, rows []okrwire.FactRow, start, end, total int) string {
	var b strings.Builder
	title := in.Title
	if title == "" {
		title = "OKR facts"
	}
	fmt.Fprintf(&b, "%s: rows %d-%d of %d", title, start+1, end, total)
	if len(in.Columns) > 0 {
		b.WriteString("; columns: ")
		headers := make([]string, 0, len(in.Columns))
		for _, ref := range in.Columns {
			headers = append(headers, columnHeader(spec, ref))
		}
		b.WriteString(strings.Join(headers, ", "))
	} else {
		names := make([]string, 0, len(in.Series))
		for _, series := range in.Series {
			name := series.Label
			if name == "" {
				name = string(series.Column)
			}
			names = append(names, name)
		}
		b.WriteString("; series: ")
		b.WriteString(strings.Join(names, ", "))
	}
	preview := rows
	if len(preview) > 3 {
		preview = preview[:3]
	}
	for _, row := range preview {
		b.WriteString("\n")
		key := factRowKey(spec, row)
		if len(in.Columns) > 0 {
			cells := make([]string, 0, len(in.Columns))
			for _, ref := range in.Columns {
				cells = append(cells, factCellText(row.Values[ref.ID]))
			}
			fmt.Fprintf(&b, "%s: %s", key, strings.Join(cells, " | "))
		} else {
			values := make([]string, 0, len(in.Series))
			for _, series := range in.Series {
				text := "—"
				if value, ok := factNumeric(row.Values[series.Column]); ok {
					text = formatFactNumber(value)
				}
				values = append(values, text)
			}
			fmt.Fprintf(&b, "%s: %s", key, strings.Join(values, " | "))
		}
	}
	text := b.String()
	if len([]rune(text)) > 1900 {
		return string([]rune(text)[:1900])
	}
	return text
}
