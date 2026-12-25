package taskworkspace

import (
	"context"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

// The presentation tools ship their JSON schemas inline because the layout contract is module-local and these
// names are registered directly in module.json. The core only ever shows the schema to the model; all validation
// stays in the module.

const okrPresentationSpecSchema = `{
  "type": "object",
  "additionalProperties": false,
  "required": ["schema_version", "kind"],
  "properties": {
    "schema_version": {"type": "string", "minLength": 1, "maxLength": 160, "description": "Version of the registered structured fact contract, e.g. migration-stages-v1."},
    "kind": {"type": "string", "enum": ["table", "matrix_grid", "chart"], "description": "Static renderer: table (up to 100 rows/page), matrix_grid (16 labeled rows/page), or chart (up to 4 numeric series)."},
    "title": {"type": "string", "maxLength": 80, "description": "Optional plain-text heading; no HTML or markup."},
    "columns": {
      "type": "array", "maxItems": 16,
      "items": {
        "type": "object", "additionalProperties": false, "required": ["id"],
        "properties": {
          "id": {"type": "string", "minLength": 1, "maxLength": 160, "description": "Declared FactSpec column id."},
          "label": {"type": "string", "maxLength": 64, "description": "Optional static column heading."}
        }
      }
    },
    "series": {
      "type": "array", "maxItems": 4,
      "items": {
        "type": "object", "additionalProperties": false, "required": ["column"],
        "properties": {
          "column": {"type": "string", "minLength": 1, "maxLength": 160, "description": "Declared numeric FactSpec column id."},
          "label": {"type": "string", "maxLength": 64}
        }
      }
    },
    "group_by": {"type": "string", "description": "Optional declared column id used to group rows."},
    "order_by": {
      "type": "object", "additionalProperties": false, "required": ["column"],
      "properties": {
        "column": {"type": "string", "minLength": 1, "maxLength": 160},
        "descending": {"type": "boolean"}
      }
    },
    "chart_kind": {"type": "string", "enum": ["", "bar", "line", "area"], "description": "Chart mark; empty defaults to bar."}
  }
}`

const okrPresentationWriteSchema = `{
  "type": "object",
  "additionalProperties": false,
  "required": ["direction_id", "spec"],
  "properties": {
    "direction_id": {"type": "string", "minLength": 1, "maxLength": 160},
    "tenure_id": {"type": "string", "maxLength": 160, "description": "Optional; the live lead tenure is authoritative. 'current' addresses the legacy scope for reads only."},
    "expected_revision": {"type": "integer", "minimum": 0, "description": "For update: the current layout revision. For publish: 0 or omitted."},
    "spec": ` + okrPresentationSpecSchema + `
  }
}`

const okrPresentationClearSchema = `{
  "type": "object",
  "additionalProperties": false,
  "required": ["direction_id"],
  "properties": {
    "direction_id": {"type": "string", "minLength": 1, "maxLength": 160},
    "tenure_id": {"type": "string", "maxLength": 160},
    "expected_revision": {"type": "integer", "minimum": 0, "description": "Optional optimistic revision; 0 clears the current layout."}
  }
}`

const okrPresentationCapabilitiesSchema = `{
  "type": "object",
  "additionalProperties": false,
  "required": ["direction_id", "schema_version"],
  "properties": {
    "direction_id": {"type": "string", "minLength": 1, "maxLength": 160},
    "schema_version": {"type": "string", "minLength": 1, "maxLength": 160}
  }
}`

type okrPresentationWriteArgs struct {
	DirectionID      string                   `json:"direction_id"`
	TenureID         string                   `json:"tenure_id,omitempty"`
	ExpectedRevision uint64                   `json:"expected_revision,omitempty"`
	Spec             okrwire.PresentationSpec `json:"spec"`
}

type okrPresentationClearArgs struct {
	DirectionID      string `json:"direction_id"`
	TenureID         string `json:"tenure_id,omitempty"`
	ExpectedRevision uint64 `json:"expected_revision,omitempty"`
}

type okrPresentationCapabilitiesArgs struct {
	DirectionID   string `json:"direction_id"`
	SchemaVersion string `json:"schema_version"`
}

// okrPresentationCapabilities is the read-only contract metadata a lead needs to author a layout. It never
// includes fact rows.
type okrPresentationCapabilities struct {
	DirectionID         okrwire.DirectionID        `json:"direction_id"`
	SchemaVersion       string                     `json:"schema_version"`
	ContractFingerprint string                     `json:"contract_fingerprint"`
	FactSpec            okrwire.FactSpec           `json:"fact_spec"`
	SupportedKinds      []okrwire.PresentationKind `json:"supported_kinds"`
	PageRows            map[string]int             `json:"page_rows"`
	MaxColumns          int                        `json:"max_columns"`
	MaxSeries           int                        `json:"max_series"`
	MaxViewBytes        int                        `json:"max_view_bytes"`
}

func okrPresentationTools(store *okrStore) []modapi.MCPTool {
	capabilities := modapi.Tool("workspace_okr_presentation_capabilities",
		"Inspect the registered structured fact contract (columns, types, reductions, fingerprint) available for a direction's OKR presentation layout. Read-only; returns no fact rows.",
		modapi.ToolSchema(okrPresentationCapabilitiesSchema),
		func(ctx context.Context, _ modapi.ToolCall, in okrPresentationCapabilitiesArgs) (modapi.ToolResult, error) {
			spec, err := store.resolveFactContract(ctx, in.DirectionID, in.SchemaVersion)
			if err != nil {
				return modapi.ToolResult{}, err
			}
			fingerprint, err := okr.FactContractFingerprint(spec, "", "")
			if err != nil {
				return modapi.ToolResult{}, okrInvalidf("%v", err)
			}
			return toolWorkspaceResult(okrPresentationCapabilities{
				DirectionID:         okrwire.DirectionID(in.DirectionID),
				SchemaVersion:       in.SchemaVersion,
				ContractFingerprint: fingerprint,
				FactSpec:            spec,
				SupportedKinds: []okrwire.PresentationKind{
					okrwire.PresentationTable, okrwire.PresentationMatrixGrid, okrwire.PresentationChart,
				},
				PageRows: map[string]int{
					string(okrwire.PresentationTable):      okr.PresentationTablePageRows,
					string(okrwire.PresentationMatrixGrid): okr.PresentationMatrixPageRows,
					string(okrwire.PresentationChart):      okr.PresentationChartPageRows,
				},
				MaxColumns:   okr.PresentationMaxColumns,
				MaxSeries:    okr.PresentationMaxSeries,
				MaxViewBytes: modapi.ContextViewMaxBytes,
			}, nil)
		})

	publish := modapi.Tool("workspace_okr_presentation_publish",
		"Publish a new read-only OKR fact presentation layout (table/matrix_grid/chart) for a direction. Requires the live direction lead seat. References declared fact columns only; no cell values, actions, HTML or expressions. The server projects the authoritative same-batch fact snapshot.",
		modapi.ToolSchema(okrPresentationWriteSchema),
		func(ctx context.Context, call modapi.ToolCall, in okrPresentationWriteArgs) (modapi.ToolResult, error) {
			tenure, err := store.authorizeLeadCall(ctx, call, in.DirectionID, okrwire.TenureID(in.TenureID))
			if err != nil {
				return modapi.ToolResult{}, err
			}
			layout, err := store.writePresentation(ctx, okrPresentationWrite{
				DirectionID:      okrwire.DirectionID(in.DirectionID),
				ExpectedRevision: in.ExpectedRevision,
				Spec:             in.Spec,
			}, string(tenure), true)
			return toolWorkspaceResult(layout, err)
		})

	update := modapi.Tool("workspace_okr_presentation_update",
		"Update an existing OKR presentation layout. Requires the live direction lead seat and the current layout revision as expected_revision. Contract changes invalidate the layout until republished.",
		modapi.ToolSchema(okrPresentationWriteSchema),
		func(ctx context.Context, call modapi.ToolCall, in okrPresentationWriteArgs) (modapi.ToolResult, error) {
			tenure, err := store.authorizeLeadCall(ctx, call, in.DirectionID, okrwire.TenureID(in.TenureID))
			if err != nil {
				return modapi.ToolResult{}, err
			}
			layout, err := store.writePresentation(ctx, okrPresentationWrite{
				DirectionID:      okrwire.DirectionID(in.DirectionID),
				ExpectedRevision: in.ExpectedRevision,
				Spec:             in.Spec,
			}, string(tenure), false)
			return toolWorkspaceResult(layout, err)
		})

	clear := modapi.Tool("workspace_okr_presentation_clear",
		"Clear the OKR presentation layout so the board returns to its compact scalar view. Requires the live direction lead seat. Idempotent; expected_revision optionally guards concurrent clears.",
		modapi.ToolSchema(okrPresentationClearSchema),
		func(ctx context.Context, call modapi.ToolCall, in okrPresentationClearArgs) (modapi.ToolResult, error) {
			tenure, err := store.authorizeLeadCall(ctx, call, in.DirectionID, okrwire.TenureID(in.TenureID))
			if err != nil {
				return modapi.ToolResult{}, err
			}
			layout, err := store.clearPresentation(ctx, in.DirectionID, string(tenure), in.ExpectedRevision)
			return toolWorkspaceResult(layout, err)
		})

	return []modapi.MCPTool{capabilities, publish, update, clear}
}
