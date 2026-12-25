package okrwire

import "time"

// ArtifactID is the stable producer identity of one structured report.
type ArtifactID string

// ArtifactKind identifies a deterministic, structured measurement report produced outside the Hub. It deliberately
// has no shell command, script or arbitrary payload: the Hub accepts only the typed fields below.
type ArtifactKind string

const (
	// ArtifactCodeScaleReport is a source-code size report tied to a mainline commit range and file scope.
	ArtifactCodeScaleReport ArtifactKind = "code_scale_report"
	// ArtifactBenchmarkReport is a repeated performance benchmark with one environment fingerprint and P50/P95
	// readings. Quantiles from separate runs stay separate; the server never averages P95 values into a new P95.
	ArtifactBenchmarkReport ArtifactKind = "benchmark_report"
	// ArtifactStructuredReport is a generic typed flat-table fact report validated against a versioned FactSpec and
	// reduced deterministically into scalar metrics. Cells are bounded scalars, enums, short identifiers or explicit
	// missing values; nested JSON, HTML and free long text are rejected.
	ArtifactStructuredReport ArtifactKind = "structured_report"
)

// ArtifactIngestRequest imports one verified build or benchmark artifact. The producer submits facts only; the
// server derives observation IDs, trust, reconciliation, windows and attribution. There is no self/delta field.
//
// MeasuredAt is required for artifacts so timed windows remain meaningful even when MainlineOrder is present.
// SourceRef is the report's human-readable or canonical artifact reference. Code reports additionally require the
// mainline commit range and file scope; benchmark reports require a matching environment and a positive sample count.
type ArtifactIngestRequest struct {
	DirectionID    DirectionID  `json:"direction_id,omitempty"`
	TenureID       TenureID     `json:"tenure_id,omitempty"`
	CycleID        CycleID      `json:"cycle_id"`
	ArtifactID     ArtifactID   `json:"artifact_id"`
	IdempotencyKey string       `json:"idempotency_key,omitempty"`
	SourceRef      string       `json:"source_ref"`
	Kind           ArtifactKind `json:"kind"`
	MeasuredAt     time.Time    `json:"measured_at"`
	MainCommit     string       `json:"main_commit,omitempty"`
	BaseCommit     string       `json:"base_commit,omitempty"`
	MainlineOrder  *uint64      `json:"mainline_order,omitempty"`
	// DefinitionVersion, when supplied, must equal each target metric's current definition version.
	DefinitionVersion string            `json:"definition_version,omitempty"`
	CodeScale         *CodeScaleReport  `json:"code_scale,omitempty"`
	Benchmark         *BenchmarkReport  `json:"benchmark,omitempty"`
	Structured        *StructuredReport `json:"structured,omitempty"`
}

// CodeScaleReport carries deterministic size readings keyed by target series ID. Values are raw counts in the
// metric's configured unit (lines, protocol shells, dependencies, and so on), never a claimed contribution.
type CodeScaleReport struct {
	FileScope string               `json:"file_scope"`
	Values    map[SeriesID]float64 `json:"values"`
}

// BenchmarkReport carries repeated-run quantile readings keyed by target series ID. A P50 map and a P95 map may
// target different series, but one series may appear only once. The same environment fingerprint and sample count
// apply to every reading in the report.
type BenchmarkReport struct {
	EnvFingerprint string               `json:"env_fingerprint"`
	SampleCount    int                  `json:"sample_count"`
	Dispersion     *float64             `json:"dispersion,omitempty"`
	P50            map[SeriesID]float64 `json:"p50,omitempty"`
	P95            map[SeriesID]float64 `json:"p95,omitempty"`
}

// ArtifactIngestResult returns each persisted observation's authoritative reconciliation. Replayed is true when
// the durable artifact idempotency receipt answered an identical retry.
type ArtifactIngestResult struct {
	ArtifactID ArtifactID               `json:"artifact_id"`
	Replayed   bool                     `json:"replayed,omitempty"`
	Results    []ObservationWriteResult `json:"results"`
}

// FactValueKind names the strict scalar form of one fact cell. A value has exactly one kind, and Missing is explicit:
// it is never decoded into false, zero or an empty identifier by a reduction.
type FactValueKind string

const (
	FactValueBool    FactValueKind = "bool"
	FactValueNumber  FactValueKind = "number"
	FactValueEnum    FactValueKind = "enum"
	FactValueID      FactValueKind = "id"
	FactValueMissing FactValueKind = "missing"
)

// FactCellID is a short identifier value held in an id-typed fact column.
type FactCellID string

// FactValue is one bounded scalar cell. The payload field matching Kind carries the value; every other payload
// field must stay at its zero value. A number must be finite. Enum and ID text is length- and character-constrained
// by the owning FactColumn.
type FactValue struct {
	Kind   FactValueKind `json:"kind"`
	Bool   bool          `json:"bool,omitempty"`
	Number *float64      `json:"number,omitempty"`
	Enum   string        `json:"enum,omitempty"`
	ID     FactCellID    `json:"id,omitempty"`
}

// FactRow is one table row. Its identity is the value of the FactSpec.RowKey column; Values maps column IDs to typed
// cells. The map must not contain columns outside the spec.
type FactRow struct {
	Values map[FactColumnID]FactValue `json:"values"`
}

// FactProvenanceKind separates approved-script measurement from lead self-reporting.
type FactProvenanceKind string

const (
	// FactProvenanceScriptMeasured marks a table emitted by an approved deterministic script. Reductions from it
	// are QualityVerified.
	FactProvenanceScriptMeasured FactProvenanceKind = "script_measured"
	// FactProvenanceSelfReported marks a lead-submitted table for a direction without a script. Reductions from it
	// are QualityProvisional; it can never be promoted to verified or overwrite script-measured facts.
	FactProvenanceSelfReported FactProvenanceKind = "self_reported"
)

// FactScriptID identifies the approved script that produced a measured report.
type FactScriptID string

// FactApprovalID identifies the approval record for that script.
type FactApprovalID string

// FactReporterID identifies the direction lead that submitted a self-reported table.
type FactReporterID string

// FactProvenance is the explicit source boundary of one report. Script-measured reports must name the script and its
// approval; self-reported reports must not carry script identity.
type FactProvenance struct {
	Kind       FactProvenanceKind `json:"kind"`
	ScriptID   FactScriptID       `json:"script_id,omitempty"`
	ApprovalID FactApprovalID     `json:"approval_id,omitempty"`
	ReporterID FactReporterID     `json:"reporter_id,omitempty"`
}

// StructuredReport is the versioned flat two-dimensional fact table carried by a structured_report artifact. Its
// SchemaVersion must equal the Version of the FactSpec used to validate and reduce it.
type StructuredReport struct {
	SchemaVersion string         `json:"schema_version"`
	Rows          []FactRow      `json:"rows"`
	Provenance    FactProvenance `json:"provenance"`
}
