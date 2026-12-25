package okr

import (
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

// ---- builders ---------------------------------------------------------------

func factBool(v bool) okrwire.FactValue {
	return okrwire.FactValue{Kind: okrwire.FactValueBool, Bool: v}
}

func factNumber(v float64) okrwire.FactValue {
	return okrwire.FactValue{Kind: okrwire.FactValueNumber, Number: &v}
}

func factEnum(v string) okrwire.FactValue {
	return okrwire.FactValue{Kind: okrwire.FactValueEnum, Enum: v}
}

func factID(v string) okrwire.FactValue {
	return okrwire.FactValue{Kind: okrwire.FactValueID, ID: okrwire.FactCellID(v)}
}

func factMissing() okrwire.FactValue {
	return okrwire.FactValue{Kind: okrwire.FactValueMissing}
}

func scriptProvenance() okrwire.FactProvenance {
	return okrwire.FactProvenance{
		Kind:       okrwire.FactProvenanceScriptMeasured,
		ScriptID:   "plugin-stage-script",
		ApprovalID: "approval-41219",
	}
}

func selfProvenance() okrwire.FactProvenance {
	return okrwire.FactProvenance{
		Kind:       okrwire.FactProvenanceSelfReported,
		ReporterID: "direction-lead",
	}
}

func factRow(columns map[okrwire.FactColumnID]okrwire.FactValue) okrwire.FactRow {
	return okrwire.FactRow{Values: columns}
}

func evaluateOrFail(t *testing.T, spec okrwire.FactSpec, report okrwire.StructuredReport, scope, env string) StructuredFactSet {
	t.Helper()
	set, err := EvaluateStructuredReport(spec, report, scope, env)
	if err != nil {
		t.Fatalf("EvaluateStructuredReport: %v", err)
	}
	return set
}

func reductionByID(t *testing.T, set StructuredFactSet, id string) FactReduction {
	t.Helper()
	for _, reduction := range set.Reductions {
		if string(reduction.ID) == id {
			return reduction
		}
	}
	t.Fatalf("reduction %q not found in %+v", id, set.Reductions)
	return FactReduction{}
}

func requireReductionValue(t *testing.T, reduction FactReduction, want float64) {
	t.Helper()
	if reduction.Value == nil {
		t.Fatalf("reduction %q has no value (missing must not become zero)", reduction.ID)
	}
	if *reduction.Value != want {
		t.Fatalf("reduction %q value = %v, want %v", reduction.ID, *reduction.Value, want)
	}
}

// ---- scenario 1: five-stage plugin migration -------------------------------

var pluginStages = []string{"legacy_builtin", "extracted", "marketplace", "cutover", "removed"}

func pluginMigrationSpec() okrwire.FactSpec {
	columns := []okrwire.FactColumn{
		{ID: "plugin_id", Type: okrwire.FactColumnTypeID, Required: true},
		{ID: "stage", Type: okrwire.FactColumnEnum, Enum: append([]string(nil), pluginStages...), Required: true},
		{ID: "files", Type: okrwire.FactColumnNumber, Unit: "files"},
	}
	reductions := []okrwire.MetricReduction{
		{ID: "plugin_count", Op: okrwire.MetricReductionCount},
		{ID: "removed_count", Op: okrwire.MetricReductionCountMatch, Match: &okrwire.FactMatch{
			Column: "stage", Value: factEnum("removed"),
		}},
		{ID: "removed_ratio", Op: okrwire.MetricReductionRatioMatch,
			Match:         &okrwire.FactMatch{Column: "stage", Value: factEnum("removed")},
			DenominatorID: "plugins_with_stage"},
	}
	for _, stage := range pluginStages {
		stage := stage
		reductions = append(reductions, okrwire.MetricReduction{
			ID:    okrwire.MetricID("stage_" + stage + "_count"),
			Op:    okrwire.MetricReductionCountMatch,
			Match: &okrwire.FactMatch{Column: "stage", Value: factEnum(stage)},
		})
	}
	return okrwire.FactSpec{
		Version:      "plugin-stage-v1",
		RowKey:       "plugin_id",
		PopulationID: "plugins",
		Columns:      columns,
		Reductions:   reductions,
	}
}

func pluginMigrationReport(rows ...okrwire.FactRow) okrwire.StructuredReport {
	return okrwire.StructuredReport{
		SchemaVersion: "plugin-stage-v1",
		Rows:          rows,
		Provenance:    scriptProvenance(),
	}
}

func pluginRow(id, stage string, files *float64) okrwire.FactRow {
	values := map[okrwire.FactColumnID]okrwire.FactValue{
		"plugin_id": factID(id),
		"stage":     factEnum(stage),
	}
	if files != nil {
		values["files"] = factNumber(*files)
	}
	return factRow(values)
}

func TestStructuredFactsPluginMigrationFiveStages(t *testing.T) {
	spec := pluginMigrationSpec()
	rows := []okrwire.FactRow{
		pluginRow("plugin-auth", "legacy_builtin", floatPtr(42)),
		pluginRow("plugin-cache", "extracted", floatPtr(30)),
		pluginRow("plugin-sync", "marketplace", floatPtr(22)),
		pluginRow("plugin-ui", "cutover", floatPtr(18)),
		pluginRow("plugin-search", "removed", floatPtr(0)),
	}
	set := evaluateOrFail(t, spec, pluginMigrationReport(rows...), "plugins/server", "env-build-1")

	if set.RowCount != 5 {
		t.Fatalf("row count = %d, want 5", set.RowCount)
	}
	requireReductionValue(t, reductionByID(t, set, "plugin_count"), 5)
	for _, stage := range pluginStages {
		requireReductionValue(t, reductionByID(t, set, "stage_"+stage+"_count"), 1)
	}
	requireReductionValue(t, reductionByID(t, set, "removed_count"), 1)

	ratio := reductionByID(t, set, "removed_ratio")
	requireReductionValue(t, ratio, 0.2)
	if ratio.Ratio == nil {
		t.Fatal("ratio snapshot missing")
	}
	if ratio.Ratio.Numerator != 1 || ratio.Ratio.Denominator != 5 {
		t.Fatalf("ratio parts = %+v, want 1/5", ratio.Ratio)
	}
	if ratio.Ratio.DenominatorID != "plugins_with_stage" {
		t.Fatalf("denominator id = %q", ratio.Ratio.DenominatorID)
	}
	if ratio.Ratio.PopulationID != "plugins" {
		t.Fatalf("population id = %q", ratio.Ratio.PopulationID)
	}
	if ratio.PopulationID != "plugins" {
		t.Fatalf("reduction population = %q", ratio.PopulationID)
	}
	if set.Quality != QualityVerified {
		t.Fatalf("script report quality = %q, want verified", set.Quality)
	}
}

// ---- scenario 2: three-platform alignment ------------------------------------

func platformAlignmentSpec() okrwire.FactSpec {
	return okrwire.FactSpec{
		Version:      "platform-alignment-v1",
		RowKey:       "platform_id",
		PopulationID: "client_platforms",
		Columns: []okrwire.FactColumn{
			{ID: "platform_id", Type: okrwire.FactColumnTypeID, Required: true},
			{ID: "status", Type: okrwire.FactColumnEnum, Enum: []string{"aligned", "partial", "blocked"}},
		},
		Reductions: []okrwire.MetricReduction{
			{ID: "aligned_ratio", Op: okrwire.MetricReductionRatioMatch,
				Match:         &okrwire.FactMatch{Column: "status", Value: factEnum("aligned")},
				DenominatorID: "platforms_with_status"},
			{ID: "platform_count", Op: okrwire.MetricReductionCount},
		},
	}
}

func platformRow(id, status string, explicitMissing bool) okrwire.FactRow {
	values := map[okrwire.FactColumnID]okrwire.FactValue{"platform_id": factID(id)}
	if status != "" {
		values["status"] = factEnum(status)
	} else if explicitMissing {
		values["status"] = factMissing()
	}
	return factRow(values)
}

func TestStructuredFactsThreePlatformAlignment(t *testing.T) {
	spec := platformAlignmentSpec()
	report := okrwire.StructuredReport{
		SchemaVersion: spec.Version,
		Provenance:    scriptProvenance(),
		Rows: []okrwire.FactRow{
			platformRow("web", "aligned", false),
			platformRow("ios", "aligned", false),
			platformRow("android", "aligned", false),
		},
	}
	set := evaluateOrFail(t, spec, report, "", "env-clients")
	ratio := reductionByID(t, set, "aligned_ratio")
	requireReductionValue(t, ratio, 1)
	if ratio.Ratio.Denominator != 3 || ratio.Ratio.Numerator != 3 {
		t.Fatalf("ratio = %+v, want 3/3", ratio.Ratio)
	}
	requireReductionValue(t, reductionByID(t, set, "platform_count"), 3)

	// One platform has no status: it is excluded from numerator and denominator, never counted as blocked/false.
	mixed := okrwire.StructuredReport{
		SchemaVersion: spec.Version,
		Provenance:    scriptProvenance(),
		Rows: []okrwire.FactRow{
			platformRow("web", "aligned", false),
			platformRow("ios", "partial", false),
			platformRow("android", "", true),
		},
	}
	mixedSet := evaluateOrFail(t, spec, mixed, "", "env-clients")
	mixedRatio := reductionByID(t, mixedSet, "aligned_ratio")
	requireReductionValue(t, mixedRatio, 0.5)
	if mixedRatio.Ratio.Numerator != 1 || mixedRatio.Ratio.Denominator != 2 {
		t.Fatalf("missing status must be excluded: got %+v, want 1/2", mixedRatio.Ratio)
	}
	if mixedRatio.MissingRows != 1 || mixedRatio.PresentRows != 2 {
		t.Fatalf("present/missing = %d/%d, want 2/1", mixedRatio.PresentRows, mixedRatio.MissingRows)
	}
}

// ---- scenario 3: architecture convergence ----------------------------------

func architectureSpec() okrwire.FactSpec {
	return okrwire.FactSpec{
		Version:      "architecture-convergence-v1",
		RowKey:       "module_id",
		PopulationID: "modules",
		Columns: []okrwire.FactColumn{
			{ID: "module_id", Type: okrwire.FactColumnTypeID, Required: true},
			{ID: "file_count", Type: okrwire.FactColumnNumber, Unit: "files", Required: true},
			{ID: "dependency_count", Type: okrwire.FactColumnNumber, Unit: "dependencies", Required: true},
			{ID: "violation_count", Type: okrwire.FactColumnNumber, Unit: "violations", Required: true},
			{ID: "warnings", Type: okrwire.FactColumnNumber, Unit: "warnings"},
		},
		Reductions: []okrwire.MetricReduction{
			{ID: "total_files", Op: okrwire.MetricReductionSum, Column: "file_count"},
			{ID: "total_dependencies", Op: okrwire.MetricReductionSum, Column: "dependency_count"},
			{ID: "total_violations", Op: okrwire.MetricReductionSum, Column: "violation_count"},
			{ID: "clean_modules", Op: okrwire.MetricReductionCountMatch,
				Match: &okrwire.FactMatch{Column: "violation_count", Value: factNumber(0)}},
		},
	}
}

func moduleRow(id string, files, deps, violations float64, warnings *float64) okrwire.FactRow {
	values := map[okrwire.FactColumnID]okrwire.FactValue{
		"module_id":        factID(id),
		"file_count":       factNumber(files),
		"dependency_count": factNumber(deps),
		"violation_count":  factNumber(violations),
	}
	if warnings != nil {
		values["warnings"] = factNumber(*warnings)
	}
	return factRow(values)
}

func TestStructuredFactsArchitectureConvergence(t *testing.T) {
	spec := architectureSpec()
	report := okrwire.StructuredReport{
		SchemaVersion: spec.Version,
		Provenance:    scriptProvenance(),
		Rows: []okrwire.FactRow{
			moduleRow("module-auth", 120, 8, 0, floatPtr(2)),
			moduleRow("module-sync", 240, 14, 3, nil),
			moduleRow("module-ui", 90, 5, 1, floatPtr(0)),
			moduleRow("module-search", 60, 4, 0, nil),
		},
	}
	set := evaluateOrFail(t, spec, report, "server/internal/modules", "env-arch")

	requireReductionValue(t, reductionByID(t, set, "total_files"), 510)
	requireReductionValue(t, reductionByID(t, set, "total_dependencies"), 31)
	requireReductionValue(t, reductionByID(t, set, "total_violations"), 4)
	clean := reductionByID(t, set, "clean_modules")
	requireReductionValue(t, clean, 2)

	// Missing optional warnings are excluded from the sum, never treated as zero.
	// The two present values are 2 and 0, so the sum is 2 with two missing rows.
	// Add a dedicated sum reduction to assert directly.
	specWithWarnings := spec
	specWithWarnings.Reductions = append(append([]okrwire.MetricReduction{}, spec.Reductions...),
		okrwire.MetricReduction{ID: "total_warnings", Op: okrwire.MetricReductionSum, Column: "warnings"})
	warnSet := evaluateOrFail(t, specWithWarnings, report, "server/internal/modules", "env-arch")
	warn := reductionByID(t, warnSet, "total_warnings")
	requireReductionValue(t, warn, 2)
	if warn.PresentRows != 2 || warn.MissingRows != 2 {
		t.Fatalf("warnings present/missing = %d/%d, want 2/2", warn.PresentRows, warn.MissingRows)
	}
}

func TestStructuredFactsAllMissingSumIsNotZero(t *testing.T) {
	spec := architectureSpec()
	spec.Reductions = []okrwire.MetricReduction{
		{ID: "total_warnings", Op: okrwire.MetricReductionSum, Column: "warnings"},
	}
	report := okrwire.StructuredReport{
		SchemaVersion: spec.Version,
		Provenance:    scriptProvenance(),
		Rows: []okrwire.FactRow{
			moduleRow("module-auth", 1, 1, 0, nil),
			moduleRow("module-sync", 1, 1, 0, nil),
		},
	}
	set := evaluateOrFail(t, spec, report, "", "")
	warn := reductionByID(t, set, "total_warnings")
	if warn.Value != nil {
		t.Fatalf("all-missing sum must be absent, got %v", *warn.Value)
	}
	if warn.PresentRows != 0 || warn.MissingRows != 2 {
		t.Fatalf("present/missing = %d/%d, want 0/2", warn.PresentRows, warn.MissingRows)
	}
}

// ---- order-independent canonical digest ------------------------------------

func TestStructuredFactDigestIndependentOfRowOrder(t *testing.T) {
	spec := pluginMigrationSpec()
	ordered := []okrwire.FactRow{
		pluginRow("plugin-auth", "legacy_builtin", floatPtr(42)),
		pluginRow("plugin-cache", "extracted", floatPtr(30)),
		pluginRow("plugin-sync", "marketplace", floatPtr(22)),
		pluginRow("plugin-ui", "cutover", floatPtr(18)),
		pluginRow("plugin-search", "removed", floatPtr(0)),
	}
	reversed := []okrwire.FactRow{
		ordered[4], ordered[3], ordered[2], ordered[1], ordered[0],
	}
	digestA, err := CanonicalFactDigest(spec, pluginMigrationReport(ordered...))
	if err != nil {
		t.Fatal(err)
	}
	digestB, err := CanonicalFactDigest(spec, pluginMigrationReport(reversed...))
	if err != nil {
		t.Fatal(err)
	}
	if digestA != digestB {
		t.Fatalf("digests differ after row shuffle:\n%s\n%s", digestA, digestB)
	}

	setA := evaluateOrFail(t, spec, pluginMigrationReport(ordered...), "", "")
	setB := evaluateOrFail(t, spec, pluginMigrationReport(reversed...), "", "")
	if setA.Digest != setB.Digest {
		t.Fatal("evaluated digests differ after row shuffle")
	}
	for i := range setA.Reductions {
		if setA.Reductions[i].ID != setB.Reductions[i].ID ||
			!reductionValuesEqual(setA.Reductions[i], setB.Reductions[i]) {
			t.Fatalf("reduction %s changed with row order", setA.Reductions[i].ID)
		}
	}

	// An omitted optional cell and an explicit missing cell canonicalize identically.
	omitted := okrwire.StructuredReport{SchemaVersion: spec.Version, Provenance: scriptProvenance(), Rows: []okrwire.FactRow{
		{Values: map[okrwire.FactColumnID]okrwire.FactValue{"plugin_id": factID("plugin-auth"), "stage": factEnum("removed")}},
	}}
	explicit := okrwire.StructuredReport{SchemaVersion: spec.Version, Provenance: scriptProvenance(), Rows: []okrwire.FactRow{
		{Values: map[okrwire.FactColumnID]okrwire.FactValue{
			"plugin_id": factID("plugin-auth"), "stage": factEnum("removed"), "files": factMissing(),
		}},
	}}
	digestOmitted, err := CanonicalFactDigest(spec, omitted)
	if err != nil {
		t.Fatal(err)
	}
	digestExplicit, err := CanonicalFactDigest(spec, explicit)
	if err != nil {
		t.Fatal(err)
	}
	if digestOmitted != digestExplicit {
		t.Fatalf("omitted vs explicit missing digest differ: %s vs %s", digestOmitted, digestExplicit)
	}
}

func reductionValuesEqual(a, b FactReduction) bool {
	if (a.Value == nil) != (b.Value == nil) {
		return false
	}
	if a.Value != nil && *a.Value != *b.Value {
		return false
	}
	if (a.Ratio == nil) != (b.Ratio == nil) {
		return false
	}
	if a.Ratio != nil && *a.Ratio != *b.Ratio {
		return false
	}
	return a.PresentRows == b.PresentRows && a.MissingRows == b.MissingRows
}

// ---- fail-closed validation negatives --------------------------------------

func validPluginReport() okrwire.StructuredReport {
	return pluginMigrationReport(
		pluginRow("plugin-auth", "legacy_builtin", floatPtr(42)),
		pluginRow("plugin-cache", "removed", floatPtr(0)),
	)
}

func TestStructuredFactsRejectInvalidInputs(t *testing.T) {
	spec := pluginMigrationSpec()

	cases := []struct {
		name    string
		spec    okrwire.FactSpec
		report  okrwire.StructuredReport
		wantSub string
	}{
		{
			name: "duplicate row key",
			spec: spec,
			report: func() okrwire.StructuredReport {
				r := validPluginReport()
				r.Rows = append(r.Rows, pluginRow("plugin-auth", "cutover", floatPtr(1)))
				return r
			}(),
			wantSub: "duplicate fact row key",
		},
		{
			name: "unknown column",
			spec: spec,
			report: func() okrwire.StructuredReport {
				r := validPluginReport()
				r.Rows[0].Values["unknown_col"] = factEnum("x")
				return r
			}(),
			wantSub: "unknown columns",
		},
		{
			name: "invalid enum value",
			spec: spec,
			report: func() okrwire.StructuredReport {
				r := validPluginReport()
				r.Rows[0].Values["stage"] = factEnum("magic")
				return r
			}(),
			wantSub: "not allowed for column",
		},
		{
			name: "non finite number NaN",
			spec: func() okrwire.FactSpec {
				s := architectureSpec()
				return s
			}(),
			report: func() okrwire.StructuredReport {
				r := okrwire.StructuredReport{
					SchemaVersion: architectureSpec().Version,
					Provenance:    scriptProvenance(),
					Rows:          []okrwire.FactRow{moduleRow("m", 1, 1, 1, nil)},
				}
				r.Rows[0].Values["file_count"] = factNumber(math.NaN())
				return r
			}(),
			wantSub: "finite",
		},
		{
			name: "non finite number Inf",
			spec: architectureSpec(),
			report: func() okrwire.StructuredReport {
				r := okrwire.StructuredReport{
					SchemaVersion: architectureSpec().Version,
					Provenance:    scriptProvenance(),
					Rows:          []okrwire.FactRow{moduleRow("m", 1, 1, 1, nil)},
				}
				r.Rows[0].Values["file_count"] = factNumber(math.Inf(1))
				return r
			}(),
			wantSub: "finite",
		},
		{
			name: "overlong id",
			spec: spec,
			report: func() okrwire.StructuredReport {
				r := validPluginReport()
				r.Rows[0].Values["plugin_id"] = factID(strings.Repeat("a", 129))
				return r
			}(),
			wantSub: "short valid identifier",
		},
		{
			name: "illegal character id",
			spec: spec,
			report: func() okrwire.StructuredReport {
				r := validPluginReport()
				r.Rows[0].Values["plugin_id"] = factID("bad id;x")
				return r
			}(),
			wantSub: "short valid identifier",
		},
		{
			name: "missing required column",
			spec: spec,
			report: func() okrwire.StructuredReport {
				r := validPluginReport()
				delete(r.Rows[0].Values, "stage")
				return r
			}(),
			wantSub: "missing required column",
		},
		{
			name: "explicit missing required cell",
			spec: spec,
			report: func() okrwire.StructuredReport {
				r := validPluginReport()
				r.Rows[0].Values["stage"] = factMissing()
				return r
			}(),
			wantSub: "required column",
		},
		{
			name: "schema version mismatch",
			spec: spec,
			report: func() okrwire.StructuredReport {
				r := validPluginReport()
				r.SchemaVersion = "plugin-stage-v9"
				return r
			}(),
			wantSub: "does not match fact spec version",
		},
		{
			name: "missing provenance",
			spec: spec,
			report: func() okrwire.StructuredReport {
				r := validPluginReport()
				r.Provenance = okrwire.FactProvenance{}
				return r
			}(),
			wantSub: "provenance kind",
		},
		{
			name: "script provenance without approval",
			spec: spec,
			report: func() okrwire.StructuredReport {
				r := validPluginReport()
				r.Provenance = okrwire.FactProvenance{Kind: okrwire.FactProvenanceScriptMeasured, ScriptID: "s"}
				return r
			}(),
			wantSub: "approval_id",
		},
		{
			name: "self provenance carrying script",
			spec: spec,
			report: func() okrwire.StructuredReport {
				r := validPluginReport()
				r.Provenance = okrwire.FactProvenance{
					Kind: okrwire.FactProvenanceSelfReported, ScriptID: "s",
				}
				return r
			}(),
			wantSub: "must not carry script",
		},
		{
			name: "empty rows",
			spec: spec,
			report: okrwire.StructuredReport{
				SchemaVersion: spec.Version, Provenance: scriptProvenance(),
			},
			wantSub: "contains no rows",
		},
		{
			name: "row without values",
			spec: spec,
			report: okrwire.StructuredReport{
				SchemaVersion: spec.Version,
				Provenance:    scriptProvenance(),
				Rows:          []okrwire.FactRow{{Values: nil}},
			},
			wantSub: "has no values",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateStructuredReport(tc.spec, tc.report)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error %q does not contain %q", err.Error(), tc.wantSub)
			}
		})
	}
}

func TestStructuredFactsRejectInvalidSpecs(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*okrwire.FactSpec)
		wantSub string
	}{
		{
			name: "unknown reduction op",
			mutate: func(s *okrwire.FactSpec) {
				s.Reductions[0].Op = "median"
			},
			wantSub: "invalid op",
		},
		{
			name: "ratio without denominator",
			mutate: func(s *okrwire.FactSpec) {
				for i := range s.Reductions {
					if s.Reductions[i].Op == okrwire.MetricReductionRatioMatch {
						s.Reductions[i].DenominatorID = ""
					}
				}
			},
			wantSub: "needs a denominator_id",
		},
		{
			name: "sum on enum column",
			mutate: func(s *okrwire.FactSpec) {
				s.Reductions = []okrwire.MetricReduction{{
					ID: "bad_sum", Op: okrwire.MetricReductionSum, Column: "stage",
				}}
			},
			wantSub: "must be numeric",
		},
		{
			name: "match unknown column",
			mutate: func(s *okrwire.FactSpec) {
				s.Reductions = []okrwire.MetricReduction{{
					ID: "bad_match", Op: okrwire.MetricReductionCountMatch,
					Match: &okrwire.FactMatch{Column: "nope", Value: factEnum("x")},
				}}
			},
			wantSub: "unknown column",
		},
		{
			name: "count with match",
			mutate: func(s *okrwire.FactSpec) {
				s.Reductions[0].Match = &okrwire.FactMatch{Column: "stage", Value: factEnum("removed")}
			},
			wantSub: "takes no column, match or denominator",
		},
		{
			name:    "row key not a column",
			mutate:  func(s *okrwire.FactSpec) { s.RowKey = "missing" },
			wantSub: "not a declared column",
		},
		{
			name: "row key wrong type",
			mutate: func(s *okrwire.FactSpec) {
				s.RowKey = "stage"
			},
			wantSub: "must be of type id",
		},
		{
			name: "duplicate column id",
			mutate: func(s *okrwire.FactSpec) {
				s.Columns = append(s.Columns, okrwire.FactColumn{
					ID: "stage", Type: okrwire.FactColumnEnum, Enum: pluginStages,
				})
			},
			wantSub: "duplicate fact column id",
		},
		{
			name: "enum column without values",
			mutate: func(s *okrwire.FactSpec) {
				for i := range s.Columns {
					if s.Columns[i].ID == "stage" {
						s.Columns[i].Enum = nil
					}
				}
			},
			wantSub: "needs an allowed value list",
		},
		{
			name: "enum list on id column",
			mutate: func(s *okrwire.FactSpec) {
				for i := range s.Columns {
					if s.Columns[i].ID == "plugin_id" {
						s.Columns[i].Enum = []string{"a"}
					}
				}
			},
			wantSub: "cannot declare enum values",
		},
		{
			name: "duplicate reduction id",
			mutate: func(s *okrwire.FactSpec) {
				s.Reductions = append(s.Reductions, s.Reductions[0])
			},
			wantSub: "duplicate fact reduction id",
		},
		{
			name:    "missing population",
			mutate:  func(s *okrwire.FactSpec) { s.PopulationID = "" },
			wantSub: "population_id",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			spec := pluginMigrationSpec()
			tc.mutate(&spec)
			err := ValidateFactSpec(spec)
			if err == nil {
				t.Fatalf("expected error containing %q", tc.wantSub)
			}
			if !strings.Contains(err.Error(), tc.wantSub) {
				t.Fatalf("error %q does not contain %q", err.Error(), tc.wantSub)
			}
		})
	}
}

// ---- provenance isolation ---------------------------------------------------

func TestStructuredFactsProvenanceIsolation(t *testing.T) {
	spec := pluginMigrationSpec()
	report := pluginMigrationReport(
		pluginRow("plugin-auth", "removed", floatPtr(0)),
		pluginRow("plugin-cache", "extracted", floatPtr(1)),
	)

	scriptSet := evaluateOrFail(t, spec, report, "", "")
	if scriptSet.Quality != QualityVerified {
		t.Fatalf("script quality = %q, want verified", scriptSet.Quality)
	}
	for _, reduction := range scriptSet.Reductions {
		if reduction.Quality != QualityVerified {
			t.Fatalf("reduction %s quality = %q", reduction.ID, reduction.Quality)
		}
	}

	selfReport := report
	selfReport.Provenance = selfProvenance()
	selfSet := evaluateOrFail(t, spec, selfReport, "", "")
	if selfSet.Quality != QualityProvisional {
		t.Fatalf("self-reported quality = %q, want provisional", selfSet.Quality)
	}
	for _, reduction := range selfSet.Reductions {
		if reduction.Quality != QualityProvisional {
			t.Fatalf("self reduction %s quality = %q, want provisional", reduction.ID, reduction.Quality)
		}
	}

	// Identical rows keep the same values, but the source boundary is part of the fact digest.
	if scriptSet.Digest == selfSet.Digest {
		t.Fatal("script and self-reported digests must differ by provenance")
	}

	if ProvenanceMayOverride(scriptProvenance(), selfProvenance()) {
		t.Fatal("self-reported provenance must never overwrite script-measured facts")
	}
	if !ProvenanceMayOverride(selfProvenance(), scriptProvenance()) {
		t.Fatal("script measurement may replace provisional self-reporting")
	}
	if !ProvenanceMayOverride(scriptProvenance(), scriptProvenance()) {
		t.Fatal("same-source replacement follows idempotency and must be allowed by the predicate")
	}

	if _, err := FactProvenanceQuality(okrwire.FactProvenance{}); err == nil {
		t.Fatal("invalid provenance must fail quality mapping")
	}
}

// ---- contract fingerprint and definition migration --------------------------

func TestStructuredFactContractFingerprintDimensions(t *testing.T) {
	spec := pluginMigrationSpec()
	base, err := FactContractFingerprint(spec, "scope-a", "env-a")
	if err != nil {
		t.Fatal(err)
	}

	change := func(mutate func(*okrwire.FactSpec), scope, env string) string {
		t.Helper()
		modified := pluginMigrationSpec()
		mutate(&modified)
		hash, err := FactContractFingerprint(modified, scope, env)
		if err != nil {
			t.Fatal(err)
		}
		return hash
	}

	if h := change(func(s *okrwire.FactSpec) {
		s.Columns[1].Enum = append(s.Columns[1].Enum, "deprecated")
	}, "scope-a", "env-a"); h == base {
		t.Fatal("column enum change must change contract fingerprint")
	}
	if h := change(func(s *okrwire.FactSpec) {
		s.Columns[2].Type = okrwire.FactColumnTypeID
	}, "scope-a", "env-a"); h == base {
		t.Fatal("column type change must change contract fingerprint")
	}
	if h := change(func(s *okrwire.FactSpec) {
		s.PopulationID = "plugins-v2"
	}, "scope-a", "env-a"); h == base {
		t.Fatal("population change must change contract fingerprint")
	}
	if h := change(func(s *okrwire.FactSpec) {
		s.Reductions = append(s.Reductions, okrwire.MetricReduction{
			ID: "extra", Op: okrwire.MetricReductionCount,
		})
	}, "scope-a", "env-a"); h == base {
		t.Fatal("reduction rule change must change contract fingerprint")
	}
	if h, err := FactContractFingerprint(spec, "scope-b", "env-a"); err != nil || h == base {
		t.Fatalf("scope change must change fingerprint: %q %v", h, err)
	}
	if h, err := FactContractFingerprint(spec, "scope-a", "env-b"); err != nil || h == base {
		t.Fatalf("environment change must change fingerprint: %q %v", h, err)
	}

	// Column and reduction declaration order is not part of the contract identity.
	reordered := pluginMigrationSpec()
	reordered.Columns[0], reordered.Columns[2] = reordered.Columns[2], reordered.Columns[0]
	reordered.Reductions[0], reordered.Reductions[1] = reordered.Reductions[1], reordered.Reductions[0]
	reorderedHash, err := FactContractFingerprint(reordered, "scope-a", "env-a")
	if err != nil {
		t.Fatal(err)
	}
	if reorderedHash != base {
		t.Fatal("reordering columns or reductions changed the contract fingerprint")
	}
}

func TestStructuredFactMigrationDetectsPopulationAndDenominator(t *testing.T) {
	spec := platformAlignmentSpec()
	from, err := FactContractIdentity(spec, "", "env-clients", "platforms_with_status")
	if err != nil {
		t.Fatal(err)
	}
	if migration := FactDefinitionMigration(from, from, "obs-1", "obs-2"); migration != nil {
		t.Fatalf("same contract must not migrate: %+v", migration)
	}

	// Population definition changes: not business progress.
	popSpec := platformAlignmentSpec()
	popSpec.PopulationID = "client_platforms_v2"
	toPop, err := FactContractIdentity(popSpec, "", "env-clients", "platforms_with_status")
	if err != nil {
		t.Fatal(err)
	}
	migration := FactDefinitionMigration(from, toPop, "obs-1", "obs-2")
	if migration == nil {
		t.Fatal("population change must produce DefinitionMigration")
	}
	if migration.FromPopulationID != "client_platforms" || migration.ToPopulationID != "client_platforms_v2" {
		t.Fatalf("population migration IDs = %q -> %q", migration.FromPopulationID, migration.ToPopulationID)
	}
	if migration.FromObsID != "obs-1" || migration.ToObsID != "obs-2" {
		t.Fatalf("migration observation ids = %q -> %q", migration.FromObsID, migration.ToObsID)
	}

	// Denominator definition changes even when the population stays the same.
	toDen, err := FactContractIdentity(spec, "", "env-clients", "platforms_with_status_v2")
	if err != nil {
		t.Fatal(err)
	}
	denMigration := FactDefinitionMigration(from, toDen, "obs-1", "obs-2")
	if denMigration == nil {
		t.Fatal("denominator change must produce DefinitionMigration")
	}
	if denMigration.FromDenominatorID != "platforms_with_status" ||
		denMigration.ToDenominatorID != "platforms_with_status_v2" {
		t.Fatalf("denominator migration IDs = %q -> %q",
			denMigration.FromDenominatorID, denMigration.ToDenominatorID)
	}

	// A column/reduction rule change flips the contract fingerprint.
	changedSpec := platformAlignmentSpec()
	changedSpec.Columns[1].Enum = []string{"aligned", "partial", "blocked", "unknown"}
	toChanged, err := FactContractIdentity(changedSpec, "", "env-clients", "platforms_with_status")
	if err != nil {
		t.Fatal(err)
	}
	if migration := FactDefinitionMigration(from, toChanged, "obs-1", "obs-2"); migration == nil {
		t.Fatal("contract rule change must produce DefinitionMigration")
	}

	// Scope and comparable environment changes are incomparable too.
	toScope, err := FactContractIdentity(spec, "new-scope", "env-clients", "platforms_with_status")
	if err != nil {
		t.Fatal(err)
	}
	if migration := FactDefinitionMigration(from, toScope, "obs-1", "obs-2"); migration == nil {
		t.Fatal("scope change must produce DefinitionMigration")
	}
	toEnv, err := FactContractIdentity(spec, "", "env-other", "platforms_with_status")
	if err != nil {
		t.Fatal(err)
	}
	if migration := FactDefinitionMigration(from, toEnv, "obs-1", "obs-2"); migration == nil {
		t.Fatal("environment change must produce DefinitionMigration")
	}
}

// ---- first valid measurement establishes the real baseline -----------------

func TestStructuredFactBaselineFromFirstMeasurement(t *testing.T) {
	spec := pluginMigrationSpec()
	first := evaluateOrFail(t, spec, pluginMigrationReport(
		pluginRow("plugin-auth", "extracted", floatPtr(30)),
		pluginRow("plugin-cache", "removed", floatPtr(0)),
	), "", "")
	second := evaluateOrFail(t, spec, pluginMigrationReport(
		pluginRow("plugin-auth", "removed", floatPtr(0)),
		pluginRow("plugin-cache", "removed", floatPtr(0)),
	), "", "")

	baseline, quality, ok := FirstMeasuredFactBaseline([]StructuredFactSet{first, second}, "removed_count")
	if !ok {
		t.Fatal("first report has a removed_count value")
	}
	if baseline != 1 {
		t.Fatalf("baseline = %v, want first measured value 1 (never zero-filled)", baseline)
	}
	if quality != QualityVerified {
		t.Fatalf("baseline quality = %q, want verified", quality)
	}
	requireReductionValue(t, reductionByID(t, second, "removed_count"), 2)

	// A first set whose reduction is all-missing must not establish a zero baseline; the next present set does.
	missingSpec := architectureSpec()
	missingSpec.Reductions = []okrwire.MetricReduction{
		{ID: "warnings", Op: okrwire.MetricReductionSum, Column: "warnings"},
	}
	firstMissing := evaluateOrFail(t, missingSpec, okrwire.StructuredReport{
		SchemaVersion: missingSpec.Version,
		Provenance:    scriptProvenance(),
		Rows:          []okrwire.FactRow{moduleRow("m", 1, 1, 0, nil)},
	}, "", "")
	secondPresent := evaluateOrFail(t, missingSpec, okrwire.StructuredReport{
		SchemaVersion: missingSpec.Version,
		Provenance:    scriptProvenance(),
		Rows:          []okrwire.FactRow{moduleRow("m", 1, 1, 0, floatPtr(3))},
	}, "", "")
	value, _, found := FirstMeasuredFactBaseline([]StructuredFactSet{firstMissing, secondPresent}, "warnings")
	if !found || value != 3 {
		t.Fatalf("baseline = %v found=%v, want 3 from first present measurement", value, found)
	}

	// Self-reported first measurement establishes a provisional (never verified) baseline.
	selfSet := evaluateOrFail(t, spec, okrwire.StructuredReport{
		SchemaVersion: spec.Version,
		Provenance:    selfProvenance(),
		Rows:          []okrwire.FactRow{pluginRow("plugin-auth", "removed", nil)},
	}, "", "")
	_, selfQuality, ok := FirstMeasuredFactBaseline([]StructuredFactSet{selfSet}, "removed_count")
	if !ok || selfQuality != QualityProvisional {
		t.Fatalf("self baseline quality = %q ok=%v, want provisional", selfQuality, ok)
	}
}

// ---- additive wire contract -------------------------------------------------

func TestStructuredReportWireRoundTrip(t *testing.T) {
	request := okrwire.ArtifactIngestRequest{
		CycleID:    "cycle-1",
		ArtifactID: "artifact-1",
		SourceRef:  "artifact://structured/1",
		Kind:       okrwire.ArtifactStructuredReport,
		Structured: &okrwire.StructuredReport{
			SchemaVersion: "plugin-stage-v1",
			Provenance:    scriptProvenance(),
			Rows: []okrwire.FactRow{{Values: map[okrwire.FactColumnID]okrwire.FactValue{
				"plugin_id": factID("plugin-auth"),
				"stage":     factEnum("removed"),
			}}},
		},
	}
	raw, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"structured_report"`) {
		t.Fatalf("wire payload missing kind: %s", raw)
	}
	var decoded okrwire.ArtifactIngestRequest
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Kind != okrwire.ArtifactStructuredReport || decoded.Structured == nil {
		t.Fatalf("decoded request lost structured payload: %+v", decoded)
	}
	if decoded.Structured.Rows[0].Values["stage"].Enum != "removed" {
		t.Fatalf("decoded row value = %+v", decoded.Structured.Rows[0].Values["stage"])
	}

	// The two existing report kinds remain unchanged.
	if okrwire.ArtifactCodeScaleReport != "code_scale_report" ||
		okrwire.ArtifactBenchmarkReport != "benchmark_report" {
		t.Fatal("existing artifact kind literals changed")
	}
}

func TestStructuredFactTokenCharset(t *testing.T) {
	valid := []string{"web", "plugin-auth", "module/core", "a.b_c@x:1-2", "approval-41219"}
	for _, token := range valid {
		if !validFactToken(token) {
			t.Fatalf("token %q should be valid", token)
		}
	}
	invalid := []string{"", ".leading", "-leading", "has space", "semicolon;", "unicode-é", strings.Repeat("a", 129)}
	for _, token := range invalid {
		if validFactToken(token) {
			t.Fatalf("token %q should be invalid", token)
		}
	}
}
