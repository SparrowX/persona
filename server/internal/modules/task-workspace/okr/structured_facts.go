package okr

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"sort"

	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

// Bounds keep fact cells short and fully bounded. Free text, nested objects and HTML have no representation in the
// contract, so these limits only protect identifier and unit metadata.
const (
	factTokenMaxLength   = 128
	factVersionMaxLength = 64
	factUnitMaxLength    = 32
	factEnumMaxLength    = 64
	factEnumMaxCount     = 64
	factScopeMaxLength   = 512
	factEnvMaxLength     = 256
)

// factTokenAllowed reports whether c is legal inside a short identifier. The first character must be alphanumeric;
// later characters additionally allow . _ @ : / -. Identifiers are ASCII-only; non-ASCII bytes are rejected.
func factTokenAllowed(c byte, first bool) bool {
	alnum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
	if alnum {
		return true
	}
	if first {
		return false
	}
	switch c {
	case '.', '_', '@', ':', '/', '-':
		return true
	default:
		return false
	}
}

// The deterministic result records live in the okrwire contract package; the engine owns validation,
// fingerprinting and reduction functions below. The aliases keep the engine's public facade under okr.
type (
	FactReduction          = okrwire.FactReduction
	StructuredFactSet      = okrwire.StructuredFactSet
	FactDefinitionIdentity = okrwire.FactDefinitionIdentity
)

// ValidateFactSpec validates the versioned measurement contract at an external input boundary.
func ValidateFactSpec(spec okrwire.FactSpec) error {
	if len(spec.Version) == 0 || len(spec.Version) > factVersionMaxLength || !validFactToken(spec.Version) {
		return fmt.Errorf("okr: fact spec version must be a short identifier of at most %d characters", factVersionMaxLength)
	}
	if !validFactToken(string(spec.RowKey)) {
		return fmt.Errorf("okr: fact spec row_key %q is invalid", spec.RowKey)
	}
	if !validFactToken(string(spec.PopulationID)) {
		return fmt.Errorf("okr: fact spec population_id %q is invalid", spec.PopulationID)
	}
	if len(spec.Columns) == 0 {
		return fmt.Errorf("okr: fact spec %q needs at least one column", spec.Version)
	}

	columns := make(map[okrwire.FactColumnID]okrwire.FactColumn, len(spec.Columns))
	for i, column := range spec.Columns {
		if !validFactToken(string(column.ID)) {
			return fmt.Errorf("okr: fact spec column %d has an invalid id %q", i, column.ID)
		}
		if _, exists := columns[column.ID]; exists {
			return fmt.Errorf("okr: duplicate fact column id %q", column.ID)
		}
		switch column.Type {
		case okrwire.FactColumnBool, okrwire.FactColumnNumber, okrwire.FactColumnEnum, okrwire.FactColumnTypeID:
		default:
			return fmt.Errorf("okr: fact column %q has invalid type %q", column.ID, column.Type)
		}
		if !validFactUnit(column.Unit) {
			return fmt.Errorf("okr: fact column %q unit must be a short bounded label", column.ID)
		}
		if column.Type == okrwire.FactColumnEnum {
			if len(column.Enum) == 0 {
				return fmt.Errorf("okr: enum column %q needs an allowed value list", column.ID)
			}
			if len(column.Enum) > factEnumMaxCount {
				return fmt.Errorf("okr: enum column %q allows at most %d values", column.ID, factEnumMaxCount)
			}
			seen := make(map[string]struct{}, len(column.Enum))
			for _, value := range column.Enum {
				if !validFactToken(value) || len(value) > factEnumMaxLength {
					return fmt.Errorf("okr: enum column %q has invalid allowed value %q", column.ID, value)
				}
				if _, dup := seen[value]; dup {
					return fmt.Errorf("okr: enum column %q lists value %q more than once", column.ID, value)
				}
				seen[value] = struct{}{}
			}
		} else if len(column.Enum) > 0 {
			return fmt.Errorf("okr: fact column %q of type %q cannot declare enum values", column.ID, column.Type)
		}
		columns[column.ID] = column
	}

	rowKeyColumn, ok := columns[spec.RowKey]
	if !ok {
		return fmt.Errorf("okr: fact spec row_key %q is not a declared column", spec.RowKey)
	}
	if rowKeyColumn.Type != okrwire.FactColumnTypeID {
		return fmt.Errorf("okr: fact spec row_key column %q must be of type id", spec.RowKey)
	}

	seenReduction := make(map[MetricID]struct{}, len(spec.Reductions))
	for _, reduction := range spec.Reductions {
		if !validFactToken(string(reduction.ID)) {
			return fmt.Errorf("okr: fact reduction has invalid id %q", reduction.ID)
		}
		if _, exists := seenReduction[reduction.ID]; exists {
			return fmt.Errorf("okr: duplicate fact reduction id %q", reduction.ID)
		}
		seenReduction[reduction.ID] = struct{}{}
		if err := validateReductionRule(reduction, columns); err != nil {
			return err
		}
	}
	return nil
}

func validateReductionRule(reduction okrwire.MetricReduction, columns map[okrwire.FactColumnID]okrwire.FactColumn) error {
	switch reduction.Op {
	case okrwire.MetricReductionCount:
		if reduction.Column != "" || reduction.Match != nil || reduction.DenominatorID != "" {
			return fmt.Errorf("okr: count reduction %q takes no column, match or denominator", reduction.ID)
		}
	case okrwire.MetricReductionCountMatch, okrwire.MetricReductionRatioMatch:
		if reduction.Column != "" || reduction.Match == nil {
			return fmt.Errorf("okr: %s reduction %q needs a match and no column", reduction.Op, reduction.ID)
		}
		column, ok := columns[reduction.Match.Column]
		if !ok {
			return fmt.Errorf("okr: reduction %q matches unknown column %q", reduction.ID, reduction.Match.Column)
		}
		if reduction.Match.Value.Kind == okrwire.FactValueMissing {
			return fmt.Errorf("okr: reduction %q cannot match a missing value", reduction.ID)
		}
		if err := validateFactValue(column, reduction.Match.Value); err != nil {
			return fmt.Errorf("okr: reduction %q match: %w", reduction.ID, err)
		}
		if reduction.Op == okrwire.MetricReductionRatioMatch {
			if !validFactToken(string(reduction.DenominatorID)) {
				return fmt.Errorf("okr: ratio reduction %q needs a denominator_id", reduction.ID)
			}
		} else if reduction.DenominatorID != "" {
			return fmt.Errorf("okr: count_match reduction %q must not name a denominator", reduction.ID)
		}
	case okrwire.MetricReductionSum:
		if reduction.Match != nil || reduction.DenominatorID != "" {
			return fmt.Errorf("okr: sum reduction %q takes a column only", reduction.ID)
		}
		column, ok := columns[reduction.Column]
		if !ok {
			return fmt.Errorf("okr: sum reduction %q references unknown column %q", reduction.ID, reduction.Column)
		}
		if column.Type != okrwire.FactColumnNumber {
			return fmt.Errorf("okr: sum reduction %q column %q must be numeric", reduction.ID, reduction.Column)
		}
	default:
		return fmt.Errorf("okr: fact reduction %q has invalid op %q", reduction.ID, reduction.Op)
	}
	return nil
}

// ValidateStructuredReport validates a report against its contract. It rejects duplicate row keys, unknown columns,
// invalid enum or scalar cells, non-finite numbers, overlong or illegal identifiers, missing required columns and
// missing provenance. Missing optional cells are allowed and stay explicit.
func ValidateStructuredReport(spec okrwire.FactSpec, report okrwire.StructuredReport) error {
	if err := ValidateFactSpec(spec); err != nil {
		return err
	}
	if report.SchemaVersion != spec.Version {
		return fmt.Errorf("okr: structured report schema_version %q does not match fact spec version %q", report.SchemaVersion, spec.Version)
	}
	if err := validateFactProvenance(report.Provenance); err != nil {
		return err
	}
	if len(report.Rows) == 0 {
		return fmt.Errorf("okr: structured report %q contains no rows", report.SchemaVersion)
	}

	columns := make(map[okrwire.FactColumnID]okrwire.FactColumn, len(spec.Columns))
	for _, column := range spec.Columns {
		columns[column.ID] = column
	}
	seenKeys := make(map[okrwire.FactCellID]struct{}, len(report.Rows))
	for rowIndex, row := range report.Rows {
		if row.Values == nil {
			return fmt.Errorf("okr: structured report row %d has no values", rowIndex)
		}
		unknown := make([]string, 0)
		for columnID := range row.Values {
			if _, ok := columns[columnID]; !ok {
				unknown = append(unknown, string(columnID))
			}
		}
		if len(unknown) > 0 {
			sort.Strings(unknown)
			return fmt.Errorf("okr: structured report row %d has unknown columns %v", rowIndex, unknown)
		}

		for _, column := range spec.Columns {
			cell, present := row.Values[column.ID]
			if !present {
				if column.Required {
					return fmt.Errorf("okr: structured report row %d is missing required column %q", rowIndex, column.ID)
				}
				continue
			}
			if err := validateFactValue(column, cell); err != nil {
				return fmt.Errorf("okr: structured report row %d column %q: %w", rowIndex, column.ID, err)
			}
			if column.Required && cell.Kind == okrwire.FactValueMissing {
				return fmt.Errorf("okr: structured report row %d required column %q is missing", rowIndex, column.ID)
			}
		}

		keyColumn := columns[spec.RowKey]
		keyCell, present := row.Values[spec.RowKey]
		if !present || keyCell.Kind == okrwire.FactValueMissing {
			return fmt.Errorf("okr: structured report row %d is missing row key column %q", rowIndex, spec.RowKey)
		}
		if err := validateFactValue(keyColumn, keyCell); err != nil {
			return fmt.Errorf("okr: structured report row %d row key %q: %w", rowIndex, spec.RowKey, err)
		}
		key := keyCell.ID
		if _, duplicate := seenKeys[key]; duplicate {
			return fmt.Errorf("okr: duplicate fact row key %q", key)
		}
		seenKeys[key] = struct{}{}
	}
	return nil
}

func validateFactProvenance(provenance okrwire.FactProvenance) error {
	switch provenance.Kind {
	case okrwire.FactProvenanceScriptMeasured:
		if !validFactToken(string(provenance.ScriptID)) {
			return fmt.Errorf("okr: script_measured provenance needs a valid script_id")
		}
		if !validFactToken(string(provenance.ApprovalID)) {
			return fmt.Errorf("okr: script_measured provenance needs an approval_id")
		}
		if provenance.ReporterID != "" {
			return fmt.Errorf("okr: script_measured provenance must not carry a self-reported reporter_id")
		}
	case okrwire.FactProvenanceSelfReported:
		if provenance.ScriptID != "" || provenance.ApprovalID != "" {
			return fmt.Errorf("okr: self_reported provenance must not carry script or approval identity")
		}
		if provenance.ReporterID != "" && !validFactToken(string(provenance.ReporterID)) {
			return fmt.Errorf("okr: self_reported provenance reporter_id %q is invalid", provenance.ReporterID)
		}
	default:
		return fmt.Errorf("okr: fact provenance kind %q is required and must be script_measured or self_reported", provenance.Kind)
	}
	return nil
}

func validateFactValue(column okrwire.FactColumn, value okrwire.FactValue) error {
	switch value.Kind {
	case okrwire.FactValueMissing:
		if value.Number != nil || value.Enum != "" || value.ID != "" || value.Bool {
			return fmt.Errorf("missing cell must not carry another payload")
		}
		return nil
	case okrwire.FactValueBool:
		if column.Type != okrwire.FactColumnBool {
			return fmt.Errorf("column %q is %s, not bool", column.ID, column.Type)
		}
		if value.Number != nil || value.Enum != "" || value.ID != "" {
			return fmt.Errorf("bool cell must not carry another payload")
		}
		return nil
	case okrwire.FactValueNumber:
		if column.Type != okrwire.FactColumnNumber {
			return fmt.Errorf("column %q is %s, not number", column.ID, column.Type)
		}
		if value.Number == nil {
			return fmt.Errorf("number cell needs a value")
		}
		if !finiteFactNumber(*value.Number) {
			return fmt.Errorf("number must be finite")
		}
		if value.Bool || value.Enum != "" || value.ID != "" {
			return fmt.Errorf("number cell must not carry another payload")
		}
		return nil
	case okrwire.FactValueEnum:
		if column.Type != okrwire.FactColumnEnum {
			return fmt.Errorf("column %q is %s, not enum", column.ID, column.Type)
		}
		if value.Bool || value.Number != nil || value.ID != "" {
			return fmt.Errorf("enum cell must not carry another payload")
		}
		if !validFactToken(value.Enum) {
			return fmt.Errorf("enum value %q is not a short valid identifier", value.Enum)
		}
		for _, allowed := range column.Enum {
			if allowed == value.Enum {
				return nil
			}
		}
		return fmt.Errorf("enum value %q is not allowed for column %q", value.Enum, column.ID)
	case okrwire.FactValueID:
		if column.Type != okrwire.FactColumnTypeID {
			return fmt.Errorf("column %q is %s, not id", column.ID, column.Type)
		}
		if value.Bool || value.Number != nil || value.Enum != "" {
			return fmt.Errorf("id cell must not carry another payload")
		}
		if !validFactToken(string(value.ID)) {
			return fmt.Errorf("id value %q is not a short valid identifier", value.ID)
		}
		return nil
	default:
		return fmt.Errorf("cell has invalid kind %q", value.Kind)
	}
}

func validFactToken(value string) bool {
	if len(value) == 0 || len(value) > factTokenMaxLength {
		return false
	}
	for i := 0; i < len(value); i++ {
		if !factTokenAllowed(value[i], i == 0) {
			return false
		}
	}
	return true
}

func validFactUnit(unit string) bool {
	if unit == "" {
		return true
	}
	if len(unit) > factUnitMaxLength {
		return false
	}
	for _, r := range unit {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// FactProvenanceQuality maps the explicit source boundary to the observation quality the engine attaches to every
// derived reduction. Self-reported facts are provisional and can never read as verified.
func FactProvenanceQuality(provenance okrwire.FactProvenance) (ObservationQuality, error) {
	if err := validateFactProvenance(provenance); err != nil {
		return QualityUnspecified, err
	}
	if provenance.Kind == okrwire.FactProvenanceScriptMeasured {
		return QualityVerified, nil
	}
	return QualityProvisional, nil
}

// ProvenanceMayOverride reports whether an incoming source may replace the current authoritative source. A
// self-reported batch can never overwrite script-measured facts; script measurement may replace provisional
// self-reporting. Same-kind replacement is an idempotency question for the ledger, not a provenance override.
func ProvenanceMayOverride(current, incoming okrwire.FactProvenance) bool {
	return !(current.Kind == okrwire.FactProvenanceScriptMeasured &&
		incoming.Kind == okrwire.FactProvenanceSelfReported)
}

type canonicalFactValue struct {
	Kind   okrwire.FactValueKind `json:"kind"`
	Bool   bool                  `json:"bool"`
	Number *float64              `json:"number,omitempty"`
	Enum   string                `json:"enum,omitempty"`
	ID     okrwire.FactCellID    `json:"id,omitempty"`
}

type canonicalFactRow struct {
	Key    okrwire.FactCellID   `json:"key"`
	Values []canonicalFactValue `json:"values"`
}

type canonicalFactDigest struct {
	SchemaVersion string                 `json:"schema_version"`
	RowKey        okrwire.FactColumnID   `json:"row_key"`
	PopulationID  PopulationID           `json:"population_id"`
	Columns       []okrwire.FactColumnID `json:"columns"`
	Provenance    okrwire.FactProvenance `json:"provenance"`
	Rows          []canonicalFactRow     `json:"rows"`
}

// CanonicalFactDigest returns the order-independent SHA-256 fingerprint of a validated report. Rows are sorted by
// row key and every row's cells are emitted in the spec's column order with absent optional cells normalized to
// explicit missing. Reordering rows does not change the digest.
func CanonicalFactDigest(spec okrwire.FactSpec, report okrwire.StructuredReport) (string, error) {
	if err := ValidateStructuredReport(spec, report); err != nil {
		return "", err
	}
	rows := append([]okrwire.FactRow(nil), report.Rows...)
	sort.Slice(rows, func(i, j int) bool {
		return rowKeyValue(spec, rows[i]) < rowKeyValue(spec, rows[j])
	})

	columnIDs := make([]okrwire.FactColumnID, 0, len(spec.Columns))
	for _, column := range spec.Columns {
		columnIDs = append(columnIDs, column.ID)
	}
	canonicalRows := make([]canonicalFactRow, 0, len(rows))
	for _, row := range rows {
		cells := make([]canonicalFactValue, 0, len(spec.Columns))
		for _, column := range spec.Columns {
			cell, present := row.Values[column.ID]
			if !present {
				cell = okrwire.FactValue{Kind: okrwire.FactValueMissing}
			}
			cells = append(cells, canonicalFactValue{
				Kind:   cell.Kind,
				Bool:   cell.Bool,
				Number: normalizedFinite(cell.Number),
				Enum:   cell.Enum,
				ID:     cell.ID,
			})
		}
		canonicalRows = append(canonicalRows, canonicalFactRow{
			Key:    rowKeyValue(spec, row),
			Values: cells,
		})
	}

	raw, err := json.Marshal(canonicalFactDigest{
		SchemaVersion: report.SchemaVersion,
		RowKey:        spec.RowKey,
		PopulationID:  spec.PopulationID,
		Columns:       columnIDs,
		Provenance:    report.Provenance,
		Rows:          canonicalRows,
	})
	if err != nil {
		return "", fmt.Errorf("okr: encode fact digest: %w", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func rowKeyValue(spec okrwire.FactSpec, row okrwire.FactRow) okrwire.FactCellID {
	if cell, ok := row.Values[spec.RowKey]; ok && cell.Kind == okrwire.FactValueID {
		return cell.ID
	}
	return ""
}

func normalizedFinite(value *float64) *float64 {
	if value == nil {
		return nil
	}
	normalized := *value
	if normalized == 0 {
		// Normalize negative zero so equal numbers hash identically.
		normalized = 0
	}
	return &normalized
}

type canonicalColumn struct {
	ID       okrwire.FactColumnID   `json:"id"`
	Type     okrwire.FactColumnType `json:"type"`
	Unit     string                 `json:"unit,omitempty"`
	Enum     []string               `json:"enum,omitempty"`
	Required bool                   `json:"required,omitempty"`
}

type canonicalReduction struct {
	ID            MetricID                  `json:"id"`
	Op            okrwire.MetricReductionOp `json:"op"`
	Column        okrwire.FactColumnID      `json:"column,omitempty"`
	Match         *okrwire.FactMatch        `json:"match,omitempty"`
	DenominatorID DenominatorID             `json:"denominator_id,omitempty"`
}

type canonicalContract struct {
	Version          string               `json:"version"`
	RowKey           okrwire.FactColumnID `json:"row_key"`
	PopulationID     PopulationID         `json:"population_id"`
	Columns          []canonicalColumn    `json:"columns"`
	Reductions       []canonicalReduction `json:"reductions"`
	MeasurementScope string               `json:"measurement_scope,omitempty"`
	EnvFingerprint   string               `json:"env_fingerprint,omitempty"`
}

// FactContractFingerprint hashes every definition dimension that makes measurements comparable: column IDs, types,
// units, enum domains and required flags, reduction rules, population, measurement scope and comparable environment.
// Reordering columns or reduction rules does not change the fingerprint.
func FactContractFingerprint(spec okrwire.FactSpec, measurementScope, envFingerprint string) (string, error) {
	if err := ValidateFactSpec(spec); err != nil {
		return "", err
	}
	if len(measurementScope) > factScopeMaxLength {
		return "", fmt.Errorf("okr: measurement scope must be at most %d characters", factScopeMaxLength)
	}
	if len(envFingerprint) > factEnvMaxLength {
		return "", fmt.Errorf("okr: environment fingerprint must be at most %d characters", factEnvMaxLength)
	}

	columns := append([]okrwire.FactColumn(nil), spec.Columns...)
	sort.Slice(columns, func(i, j int) bool { return columns[i].ID < columns[j].ID })
	canonicalColumns := make([]canonicalColumn, 0, len(columns))
	for _, column := range columns {
		enumValues := append([]string(nil), column.Enum...)
		sort.Strings(enumValues)
		canonicalColumns = append(canonicalColumns, canonicalColumn{
			ID:       column.ID,
			Type:     column.Type,
			Unit:     column.Unit,
			Enum:     enumValues,
			Required: column.Required,
		})
	}

	reductions := append([]okrwire.MetricReduction(nil), spec.Reductions...)
	sort.Slice(reductions, func(i, j int) bool { return reductions[i].ID < reductions[j].ID })
	canonicalReductions := make([]canonicalReduction, 0, len(reductions))
	for _, reduction := range reductions {
		canonicalReductions = append(canonicalReductions, canonicalReduction{
			ID:            reduction.ID,
			Op:            reduction.Op,
			Column:        reduction.Column,
			Match:         reduction.Match,
			DenominatorID: reduction.DenominatorID,
		})
	}

	raw, err := json.Marshal(canonicalContract{
		Version:          spec.Version,
		RowKey:           spec.RowKey,
		PopulationID:     spec.PopulationID,
		Columns:          canonicalColumns,
		Reductions:       canonicalReductions,
		MeasurementScope: measurementScope,
		EnvFingerprint:   envFingerprint,
	})
	if err != nil {
		return "", fmt.Errorf("okr: encode fact contract fingerprint: %w", err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// FactContractIdentity builds the per-metric definition identity used to detect a migration between reports.
// denominatorID names the denominator of the ratio reduction being compared; pass empty for non-ratio metrics.
func FactContractIdentity(spec okrwire.FactSpec, measurementScope, envFingerprint string, denominatorID DenominatorID) (FactDefinitionIdentity, error) {
	fingerprint, err := FactContractFingerprint(spec, measurementScope, envFingerprint)
	if err != nil {
		return FactDefinitionIdentity{}, err
	}
	return FactDefinitionIdentity{
		Version:             spec.Version,
		PopulationID:        spec.PopulationID,
		DenominatorID:       denominatorID,
		MeasurementScope:    measurementScope,
		EnvFingerprint:      envFingerprint,
		ContractFingerprint: fingerprint,
	}, nil
}

// FactDefinitionMigration returns the existing DefinitionMigration when the contract identity changed between two
// measurements, and nil when the definition, population, denominator, scope and environment are comparable. The new
// value must not be compared against the old baseline when this is non-nil.
func FactDefinitionMigration(from, to FactDefinitionIdentity, fromObservationID, toObservationID ObservationID) *DefinitionMigration {
	changed := from.ContractFingerprint != "" && to.ContractFingerprint != "" &&
		from.ContractFingerprint != to.ContractFingerprint
	versionChanged := from.Version != "" && to.Version != "" && from.Version != to.Version
	populationChanged := from.PopulationID != "" && to.PopulationID != "" && from.PopulationID != to.PopulationID
	denominatorChanged := from.DenominatorID != "" && to.DenominatorID != "" && from.DenominatorID != to.DenominatorID
	scopeChanged := from.MeasurementScope != "" && to.MeasurementScope != "" && from.MeasurementScope != to.MeasurementScope
	environmentChanged := from.EnvFingerprint != "" && to.EnvFingerprint != "" && from.EnvFingerprint != to.EnvFingerprint
	if !changed && !versionChanged && !populationChanged && !denominatorChanged && !scopeChanged && !environmentChanged {
		return nil
	}
	migration := &DefinitionMigration{
		FromObsID: fromObservationID,
		ToObsID:   toObservationID,
	}
	if versionChanged {
		migration.FromDefinitionVersion = from.Version
		migration.ToDefinitionVersion = to.Version
	}
	if populationChanged {
		migration.FromPopulationID = from.PopulationID
		migration.ToPopulationID = to.PopulationID
	}
	if denominatorChanged {
		migration.FromDenominatorID = from.DenominatorID
		migration.ToDenominatorID = to.DenominatorID
	}
	return migration
}

// EvaluateStructuredReport validates, fingerprints and deterministically reduces one report against its contract.
// Reductions are returned in stable ID order.
func EvaluateStructuredReport(spec okrwire.FactSpec, report okrwire.StructuredReport, measurementScope, envFingerprint string) (StructuredFactSet, error) {
	digest, err := CanonicalFactDigest(spec, report)
	if err != nil {
		return StructuredFactSet{}, err
	}
	fingerprint, err := FactContractFingerprint(spec, measurementScope, envFingerprint)
	if err != nil {
		return StructuredFactSet{}, err
	}
	quality, err := FactProvenanceQuality(report.Provenance)
	if err != nil {
		return StructuredFactSet{}, err
	}

	sortedRows := append([]okrwire.FactRow(nil), report.Rows...)
	sort.Slice(sortedRows, func(i, j int) bool {
		return rowKeyValue(spec, sortedRows[i]) < rowKeyValue(spec, sortedRows[j])
	})

	columns := make(map[okrwire.FactColumnID]okrwire.FactColumn, len(spec.Columns))
	for _, column := range spec.Columns {
		columns[column.ID] = column
	}

	reductions := make([]FactReduction, 0, len(spec.Reductions))
	for _, rule := range spec.Reductions {
		result := FactReduction{
			ID:            rule.ID,
			Op:            rule.Op,
			Column:        rule.Column,
			PopulationID:  spec.PopulationID,
			DenominatorID: rule.DenominatorID,
			Quality:       quality,
		}
		switch rule.Op {
		case okrwire.MetricReductionCount:
			result.Value = factFloatPtr(float64(len(sortedRows)))
			result.PresentRows = len(sortedRows)
		case okrwire.MetricReductionCountMatch, okrwire.MetricReductionRatioMatch:
			matchColumn := columns[rule.Match.Column]
			matches, present, missing := countMatchRows(sortedRows, matchColumn, rule.Match.Value)
			result.PresentRows = present
			result.MissingRows = missing
			if rule.Op == okrwire.MetricReductionCountMatch {
				result.Value = factFloatPtr(float64(matches))
			} else {
				result.Value, result.Ratio = ratioSnapshot(matches, present, rule.DenominatorID, spec.PopulationID)
			}
		case okrwire.MetricReductionSum:
			sum, present, missing := sumNumericRows(sortedRows, columns[rule.Column])
			result.PresentRows = present
			result.MissingRows = missing
			if present > 0 {
				result.Value = factFloatPtr(sum)
			}
		}
		reductions = append(reductions, result)
	}
	sort.Slice(reductions, func(i, j int) bool { return reductions[i].ID < reductions[j].ID })

	return StructuredFactSet{
		SchemaVersion:       report.SchemaVersion,
		Digest:              digest,
		ContractFingerprint: fingerprint,
		Provenance:          report.Provenance,
		Quality:             quality,
		RowCount:            len(sortedRows),
		Reductions:          reductions,
	}, nil
}

func countMatchRows(rows []okrwire.FactRow, column okrwire.FactColumn, target okrwire.FactValue) (matches, present, missing int) {
	for _, row := range rows {
		cell, ok := row.Values[column.ID]
		if !ok || cell.Kind == okrwire.FactValueMissing {
			missing++
			continue
		}
		present++
		if factValuesEqual(cell, target) {
			matches++
		}
	}
	return matches, present, missing
}

func sumNumericRows(rows []okrwire.FactRow, column okrwire.FactColumn) (sum float64, present, missing int) {
	for _, row := range rows {
		cell, ok := row.Values[column.ID]
		if !ok || cell.Kind == okrwire.FactValueMissing {
			missing++
			continue
		}
		present++
		sum += *cell.Number
	}
	return sum, present, missing
}

func ratioSnapshot(numerator, denominator int, denominatorID DenominatorID, populationID PopulationID) (*float64, *RatioSnapshot) {
	if denominator == 0 {
		return nil, nil
	}
	value := float64(numerator) / float64(denominator)
	return &value, &RatioSnapshot{
		Numerator:     float64(numerator),
		Denominator:   float64(denominator),
		DenominatorID: denominatorID,
		PopulationID:  populationID,
	}
}

func factValuesEqual(a, b okrwire.FactValue) bool {
	if a.Kind != b.Kind {
		return false
	}
	switch a.Kind {
	case okrwire.FactValueBool:
		return a.Bool == b.Bool
	case okrwire.FactValueNumber:
		return a.Number != nil && b.Number != nil && *a.Number == *b.Number
	case okrwire.FactValueEnum:
		return a.Enum == b.Enum
	case okrwire.FactValueID:
		return a.ID == b.ID
	case okrwire.FactValueMissing:
		return true
	default:
		return false
	}
}

func finiteFactNumber(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0)
}

// FirstMeasuredFactBaseline returns the first present value of a reduction across chronologically ordered fact sets.
// A missing reduction is skipped rather than replaced by zero; the returned quality preserves whether the baseline was
// script-verified or merely self-reported provisional.
func FirstMeasuredFactBaseline(facts []StructuredFactSet, reductionID MetricID) (float64, ObservationQuality, bool) {
	for _, fact := range facts {
		for _, reduction := range fact.Reductions {
			if reduction.ID == reductionID && reduction.Value != nil {
				return *reduction.Value, reduction.Quality, true
			}
		}
	}
	return 0, QualityUnspecified, false
}

func factFloatPtr(value float64) *float64 {
	return &value
}
