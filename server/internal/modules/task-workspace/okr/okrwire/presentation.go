package okrwire

import (
	"encoding/json"
	"time"
)

// PresentationKind is the closed set of server-projected read-only layouts a direction lead may choose for a
// structured fact table. The lead references declared columns and series; it never supplies cells, literals,
// actions, HTML or expressions.
type PresentationKind string

const (
	// PresentationTable renders the referenced columns as a static wire table, up to 100 rows per page.
	PresentationTable PresentationKind = "table"
	// PresentationMatrixGrid renders one fact row per labeled matrix row, up to 16 rows and 16 columns per page.
	PresentationMatrixGrid PresentationKind = "matrix_grid"
	// PresentationChart renders up to four numeric series over the full fact population (or the wire point cap).
	PresentationChart PresentationKind = "chart"
)

// PresentationColumnRef references one declared FactSpec column by ID. Label is optional static display text;
// the server always falls back to the declared column ID and unit.
type PresentationColumnRef struct {
	ID    FactColumnID `json:"id"`
	Label string       `json:"label,omitempty"`
}

// PresentationSeriesRef references one numeric FactSpec column as a chart series.
type PresentationSeriesRef struct {
	Column FactColumnID `json:"column"`
	Label  string       `json:"label,omitempty"`
}

// PresentationOrder sorts fact rows by one declared column. String/enum values compare lexically; numeric columns
// compare by number. Ties keep the canonical row-key order, so pagination is stable across requests.
type PresentationOrder struct {
	Column     FactColumnID `json:"column"`
	Descending bool         `json:"descending,omitempty"`
}

// PresentationSpec is the constrained, lead-authored configuration of one OKR presentation layout. It carries
// references and static labels only: no row values, formulas, actions, HTML or $expr payloads. The server validates
// every reference against the versioned FactSpec and projects the authoritative same-batch FactSnapshot itself.
type PresentationSpec struct {
	// SchemaVersion must equal the FactSpec.Version the layout was published under.
	SchemaVersion string           `json:"schema_version"`
	Kind          PresentationKind `json:"kind"`
	// Title is optional static heading text, bounded and plain (no markup).
	Title string `json:"title,omitempty"`
	// Columns are the ordered table/matrix columns. Chart layouts leave this empty and use Series.
	Columns []PresentationColumnRef `json:"columns,omitempty"`
	// Series are the ordered chart series (1..4 numeric columns).
	Series []PresentationSeriesRef `json:"series,omitempty"`
	// GroupBy optionally keeps rows of one declared value together in canonical order.
	GroupBy *FactColumnID `json:"group_by,omitempty"`
	// OrderBy optionally overrides the canonical row-key ordering within groups.
	OrderBy *PresentationOrder `json:"order_by,omitempty"`
	// ChartKind selects bar/line/area for chart layouts; empty defaults to bar.
	ChartKind string `json:"chart_kind,omitempty"`
}

// PresentationStatus is the read-time coherence state of a direction's presentation layout.
type PresentationStatus string

const (
	// PresentationActive means a same-batch view was projected and validated.
	PresentationActive PresentationStatus = "active"
	// PresentationUnconfigured means no lead layout has been published for the resolved tenure.
	PresentationUnconfigured PresentationStatus = "unconfigured"
	// PresentationContractChanged means the published contract fingerprint no longer matches the registered
	// FactSpec or the snapshot was reduced under another contract; the layout is invalidated and no view is served.
	PresentationContractChanged PresentationStatus = "contract_changed"
	// PresentationCoherenceConflict means the authoritative observation index/snapshot reference is missing or
	// scope-mismatched; the read degrades to the authoritative scalar board instead of mixing batches.
	PresentationCoherenceConflict PresentationStatus = "coherence_conflict"
	// PresentationNoFacts means the current series have no structured fact batch for the layout's schema.
	PresentationNoFacts PresentationStatus = "no_facts"
	// PresentationViewTooLarge means even a single host-sized page cannot fit the 32 KiB ContextView limit.
	PresentationViewTooLarge PresentationStatus = "view_too_large"
)

// PresentationView is the opt-in, read-only projection attached to the board only when the client explicitly
// requests it. It carries the layout revision, contract and observation identity that pin pagination to one
// authoritative FactSnapshot, plus the validated static ContextView JSON for the requested page.
type PresentationView struct {
	Status PresentationStatus `json:"status"`
	Reason string             `json:"reason,omitempty"`

	LayoutRevision      uint64        `json:"layout_revision,omitempty"`
	SchemaVersion       string        `json:"schema_version,omitempty"`
	ContractFingerprint string        `json:"contract_fingerprint,omitempty"`
	ObservationID       ObservationID `json:"observation_id,omitempty"`
	// FactDigest is the order-independent digest of the pinned batch; it binds every page to the same snapshot.
	FactDigest string    `json:"fact_digest,omitempty"`
	MeasuredAt time.Time `json:"measured_at,omitempty"`
	// FreshnessState is recomputed at read time from the snapshot measured_at and the anchor series threshold.
	FreshnessState FreshnessState `json:"freshness_state,omitempty"`

	Kind     PresentationKind `json:"kind,omitempty"`
	Page     int              `json:"page,omitempty"`
	PageSize int              `json:"page_size,omitempty"`
	// TotalRows is the number of fact rows in the pinned snapshot (not just the current page).
	TotalRows int  `json:"total_rows,omitempty"`
	HasMore   bool `json:"has_more,omitempty"`

	// View is the validated wire ContextView JSON for this page. Empty when Status != active.
	View json.RawMessage `json:"view,omitempty"`
}

// PresentationLayout is the persisted, lead-managed layout metadata returned by publish/update/clear and
// capabilities reads. It never carries fact rows.
type PresentationLayout struct {
	DirectionID         DirectionID      `json:"direction_id"`
	TenureID            TenureID         `json:"tenure_id"`
	SchemaVersion       string           `json:"schema_version"`
	ContractFingerprint string           `json:"contract_fingerprint"`
	Spec                PresentationSpec `json:"spec"`
	Revision            uint64           `json:"revision"`
	UpdatedAt           time.Time        `json:"updated_at"`
}
