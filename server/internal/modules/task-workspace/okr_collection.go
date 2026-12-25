package taskworkspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

// One record for each direction tenure. Timing, enablement and script grants
// are authoritative in the scheduler and never copied into this record.
// Every field stays comparable: the ledger batch compares two admissions with
// != and the binding itself is compared in bindCollection. The population
// manifest is therefore stored as canonical JSON, not a slice.
type collectionBinding struct {
	Direction  string                `json:"direction_id"`
	Tenure     string                `json:"tenure_id"`
	Task       string                `json:"task_id"`
	Generation uint64                `json:"generation"`
	Proof      collectionSourceProof `json:"proof,omitempty"`
}

func collectionKey(direction, tenure string) string {
	return "b/" + okrIDHash(direction) + "/" + okrIDHash(tenure)
}

func (s *okrStore) checkCollectionOwner(ctx context.Context, b collectionBinding, enabled bool) (modapi.OwnedSchedule, error) {
	if s.directions == nil || s.schedules == nil || b.Direction == "" || b.Tenure == "" || b.Task == "" || b.Generation == 0 {
		return modapi.OwnedSchedule{}, errOKRForbidden
	}
	dir, err := s.directions.Direction(ctx, modapi.WorkspaceDirectionID(b.Direction))
	if err != nil {
		return modapi.OwnedSchedule{}, err
	}
	if string(dir.ID) != b.Direction || !dir.EndedAt.IsZero() || string(dir.TenureID) != b.Tenure {
		return modapi.OwnedSchedule{}, errOKRForbidden
	}
	key := collectionKey(b.Direction, b.Tenure)
	current, err := s.schedules.Inspect(ctx, key)
	if err != nil {
		return modapi.OwnedSchedule{}, err
	}
	if current.OwnerKey != key || string(current.TaskID) != b.Task || current.Generation != b.Generation || current.Activation == 0 || current.Enabled != enabled || !current.Approved {
		return modapi.OwnedSchedule{}, errOKRForbidden
	}
	return current, nil
}

// Stage a prepared, disabled task. A racing creator may only reuse the same
// reference. Neither caller may delete the winner's task on conflict.
func (s *okrStore) bindCollection(ctx context.Context, b collectionBinding) error {
	if err := s.ready(); err != nil {
		return err
	}
	if _, err := s.checkCollectionOwner(ctx, b, false); err != nil {
		return err
	}
	key := collectionKey(b.Direction, b.Tenure)
	op, err := okrPut(okrStateCollection, key, 0, []byte(key), b)
	if err != nil {
		return err
	}
	err = s.commit(ctx, []modapi.RecordOperation{op})
	if !errors.Is(err, errOKRConflict) {
		return err
	}
	record, err := s.get(ctx, okrStateCollection, key)
	if err != nil {
		return err
	}
	if record == nil {
		return errOKRConflict
	}
	existing, err := okrDecode[collectionBinding](record)
	if err != nil {
		return err
	}
	if existing != b {
		return errOKRConflict
	}
	return nil
}

type collectionAdmission struct {
	binding                                       collectionBinding
	cycle                                         string
	activation                                    uint64
	collector                                     modapi.CollectorGrant
	bindingRev, pointerRev, controlsRev, cycleRev modapi.RecordRevision
}

type collectionCycleView struct {
	cycle       string
	bindingRev  modapi.RecordRevision
	pointerRev  modapi.RecordRevision
	controlsRev modapi.RecordRevision
	cycleRev    modapi.RecordRevision
	snapshot    okrwire.CycleSnapshot
}

// activeCollectionCycle validates the explicit collection grant and the exact
// active cycle for a tenure without touching the scheduler task. Reconciliation
// uses it to decide whether to arm; admission additionally requires the live
// reverse binding and enabled task.
func (s *okrStore) activeCollectionCycle(ctx context.Context, direction, tenure string) (collectionCycleView, error) {
	var view collectionCycleView
	controls, controlRev, err := s.controls(ctx, direction, tenure)
	if err != nil {
		return view, err
	}
	if !controls.CollectionAuthorized {
		return view, errOKRForbidden
	}
	active, err := s.get(ctx, okrStateCollection, okrActiveKey(direction, tenure))
	if err != nil {
		return view, err
	}
	if active == nil {
		return view, errOKRForbidden
	}
	ptr, err := okrDecode[okrActivePointer](active)
	if err != nil {
		return view, err
	}
	if string(ptr.DirectionID) != direction || string(ptr.TenureID) != tenure || ptr.CycleID == "" {
		return view, errOKRForbidden
	}
	snapshot, cycleRecord, err := s.cycle(ctx, direction, tenure, string(ptr.CycleID))
	if err != nil {
		return view, err
	}
	c := snapshot.Cycle
	if c.ID != ptr.CycleID || c.DirectionID != ptr.DirectionID || c.TenureID != ptr.TenureID || c.Status != okrwire.CycleStatusActive {
		return view, errOKRForbidden
	}
	view.cycle = string(c.ID)
	view.pointerRev = revisionOf(active)
	view.controlsRev = controlRev
	view.cycleRev = revisionOf(cycleRecord)
	view.snapshot = snapshot
	return view, nil
}

// No fallback to the latest historical tenure or to a default cycle.
func (s *okrStore) admitCollection(ctx context.Context, direction, tenure string) (collectionAdmission, error) {
	ticket, _, err := s.admitCollectionWithCycle(ctx, direction, tenure)
	return ticket, err
}

// admitCollectionWithCycle additionally returns the live cycle snapshot used
// by the source-proof check. The snapshot contains slices and must never be
// compared wholesale or placed in collectionAdmission, which the ledger batch
// compares with !=.
func (s *okrStore) admitCollectionWithCycle(ctx context.Context, direction, tenure string) (collectionAdmission, collectionCycleView, error) {
	var denied collectionAdmission
	var view collectionCycleView
	if direction == "" || tenure == "" {
		return denied, view, errOKRForbidden
	}
	record, err := s.get(ctx, okrStateCollection, collectionKey(direction, tenure))
	if err != nil {
		return denied, view, err
	}
	if record == nil {
		return denied, view, errOKRForbidden
	}
	b, err := okrDecode[collectionBinding](record)
	if err != nil {
		return denied, view, err
	}
	if b.Direction != direction || b.Tenure != tenure {
		return denied, view, errOKRForbidden
	}
	view, err = s.activeCollectionCycle(ctx, direction, tenure)
	if err != nil {
		return denied, view, err
	}
	live, err := s.checkCollectionOwner(ctx, b, true)
	if err != nil {
		return denied, view, err
	}
	ticket := collectionAdmission{binding: b, cycle: view.cycle, activation: live.Activation, collector: live.Collector, bindingRev: revisionOf(record), pointerRev: view.pointerRev, controlsRev: view.controlsRev, cycleRev: view.cycleRev}
	return ticket, view, nil
}

// verifyCollectionProof fails closed unless the binding carries the source
// proof fixed at owner authorization and its population manifest still matches
// the live cycle. A changed definition, series scope or environment requires
// a fresh owner authorization before another script run.
func (s *okrStore) verifyCollectionProof(b collectionBinding, view collectionCycleView) error {
	if err := b.Proof.verify(view.snapshot); err != nil {
		return err
	}
	return nil
}

// collectionSourceProofVersion versions the fixed collection contract.
const collectionSourceProofVersion = 1

// Source coverage vocabulary. The hub validates the typed report and the
// population manifest; it cannot observe which node files the approved
// producer actually read, so node-side input completeness is never claimed.
const (
	collectionInputDeclaredOnly  = "declared_only"
	collectionCoverageComplete   = "complete"
	collectionCoveragePartial    = "partial"
	collectionCoverageUnverified = "unverified"
)

// collectionRuleContract names one deterministic report rule the approved
// collector may emit and the evidence the hub requires for it.
type collectionRuleContract struct {
	Kind                   string `json:"kind"`
	RequiresCommits        bool   `json:"requires_commits,omitempty"`
	RequiresFileScope      bool   `json:"requires_file_scope,omitempty"`
	RequiresEnvFingerprint bool   `json:"requires_env_fingerprint,omitempty"`
}

// collectionDependencyContract names a node-local component the collector
// depends on. Wrapper source is pinned in the module; the producer binary is
// deployed on the node and cannot be hashed by the hub.
type collectionDependencyContract struct {
	Name         string `json:"name"`
	Path         string `json:"path"`
	Verification string `json:"verification"`
}

// collectionInputContract declares one input source class and the boundary of
// hub verification for it.
type collectionInputContract struct {
	Name         string `json:"name"`
	Kind         string `json:"kind"`
	Reference    string `json:"reference"`
	Verification string `json:"verification"`
}

// collectionCollectorContract pins the reviewed program scope.
type collectionCollectorContract struct {
	Interpreter    string `json:"interpreter"`
	WrapperSHA256  string `json:"wrapper_sha256"`
	ProducerPath   string `json:"producer_path"`
	TimeoutSeconds int    `json:"timeout_seconds"`
	Output         string `json:"output"`
}

// collectionSourceContract is the immutable reviewable scope fixed for every
// binding. It is code-owned: the caller can only approve it through the
// existing owner card, never widen it.
type collectionSourceContract struct {
	Version      int                            `json:"version"`
	Collector    collectionCollectorContract    `json:"collector"`
	Rules        []collectionRuleContract       `json:"rules"`
	Dependencies []collectionDependencyContract `json:"dependencies"`
	InputSources []collectionInputContract      `json:"input_sources"`
}

// collectionPopulationItem is one series in the population manifest: the
// authoritative metric definition the collector is allowed to measure in
// the authorized cycle.
type collectionPopulationItem struct {
	SeriesID          string `json:"series_id"`
	MetricID          string `json:"metric_id"`
	DefinitionVersion string `json:"definition_version"`
	Statistic         string `json:"statistic,omitempty"`
	MeasurementScope  string `json:"measurement_scope,omitempty"`
	EnvFingerprint    string `json:"env_fingerprint,omitempty"`
}

// collectionSourceProof is the reviewable source boundary persisted in the
// binding record at owner authorization. PopulationJSON is the canonical
// encoding of the population manifest; the digest covers that encoding.
type collectionSourceProof struct {
	Version           int                   `json:"version"`
	ContractDigest    string                `json:"contract_digest"`
	PopulationDigest  string                `json:"population_digest"`
	PopulationCount   int                   `json:"population_count"`
	PopulationJSON    string                `json:"population_json"`
	CycleID           string                `json:"cycle_id"`
	CycleRevision     modapi.RecordRevision `json:"cycle_revision"`
	ControlsRevision  modapi.RecordRevision `json:"controls_revision"`
	InputVerification string                `json:"input_verification"`
	AuthorizedAt      time.Time             `json:"authorized_at"`
}

// populationManifest decodes the persisted manifest.
func (p collectionSourceProof) populationManifest() ([]collectionPopulationItem, error) {
	if p.PopulationJSON == "" {
		return nil, nil
	}
	var items []collectionPopulationItem
	if err := json.Unmarshal([]byte(p.PopulationJSON), &items); err != nil {
		return nil, err
	}
	return items, nil
}

func okrCollectionContract() collectionSourceContract {
	return collectionSourceContract{
		Version: collectionSourceProofVersion,
		Collector: collectionCollectorContract{
			Interpreter:    "/bin/sh",
			WrapperSHA256:  okrSHA256Hex([]byte(okrCollectorSource)),
			ProducerPath:   okrCollectorBinary,
			TimeoutSeconds: okrCollectorSpec().Program.TimeoutSeconds,
			Output:         modapi.ScriptJSON,
		},
		Rules: []collectionRuleContract{
			{Kind: string(okrwire.ArtifactCodeScaleReport), RequiresCommits: true, RequiresFileScope: true},
			{Kind: string(okrwire.ArtifactBenchmarkReport), RequiresEnvFingerprint: true},
		},
		Dependencies: []collectionDependencyContract{
			{Name: "collector-wrapper", Path: "/bin/sh -c <module-pinned source>", Verification: "hub_pinned_source"},
			{Name: "okr-collector-producer", Path: okrCollectorBinary, Verification: "node_unverified"},
		},
		InputSources: []collectionInputContract{
			{Name: "main-base-commit-range", Kind: "git_commit_range", Reference: "artifact main_commit..base_commit, full 40-hex distinct commits", Verification: "server_validated"},
			{Name: "code-scale-file-scope", Kind: "file_scope", Reference: "metric measurement_scope when configured", Verification: "server_validated"},
			{Name: "benchmark-environment", Kind: "benchmark_environment", Reference: "series environment fingerprint and positive sample count", Verification: "server_validated"},
			{Name: "node-local-collector-inputs", Kind: "node_files_and_processes", Reference: "files, repositories and process data read by the producer on the pinned node", Verification: "node_unverified"},
		},
	}
}

func okrSHA256Hex(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func okrCanonicalDigest(value any) string {
	data, err := json.Marshal(value)
	if err != nil {
		// All contract and manifest values are plain structs and strings.
		panic("okr: cannot digest collection source contract: " + err.Error())
	}
	return okrSHA256Hex(data)
}

// okrCollectionPopulation projects the cycle definitions into the ordered
// population manifest. The order is canonical so the digest is stable.
func okrCollectionPopulation(snapshot okrwire.CycleSnapshot) []collectionPopulationItem {
	metrics := make(map[string]okrwire.MetricSpec, len(snapshot.Metrics))
	for _, metric := range snapshot.Metrics {
		metrics[string(metric.ID)] = metric
	}
	items := make([]collectionPopulationItem, 0, len(snapshot.Series))
	for _, series := range snapshot.Series {
		metric := metrics[string(series.MetricID)]
		items = append(items, collectionPopulationItem{
			SeriesID:          string(series.ID),
			MetricID:          string(series.MetricID),
			DefinitionVersion: metric.DefinitionVersion,
			Statistic:         metric.Statistic,
			MeasurementScope:  metric.MeasurementScope,
			EnvFingerprint:    series.EnvFingerprint,
		})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].SeriesID < items[j].SeriesID })
	return items
}

// verify checks the fixed contract and the population manifest against the
// live cycle. An empty population is not a complete measurement universe and
// therefore cannot pass an execution gate.
func (p *collectionSourceProof) verify(snapshot okrwire.CycleSnapshot) error {
	if p == nil {
		return errOKRForbidden
	}
	if p.Version != collectionSourceProofVersion ||
		p.ContractDigest != okrCanonicalDigest(okrCollectionContract()) ||
		p.InputVerification != collectionInputDeclaredOnly {
		return errOKRForbidden
	}
	if p.CycleID != string(snapshot.Cycle.ID) {
		return errOKRForbidden
	}
	items := okrCollectionPopulation(snapshot)
	if len(items) == 0 {
		return errOKRForbidden
	}
	if okrCanonicalDigest(items) != p.PopulationDigest {
		return errOKRForbidden
	}
	return nil
}

// stampCollectionProof fixes the current contract and population manifest into
// the binding record at owner authorization. The compare-and-swap follows the
// current revision; a concurrent binding change fails instead of overwriting.
func (s *okrStore) stampCollectionProof(ctx context.Context, b collectionBinding, view collectionCycleView) error {
	population := okrCollectionPopulation(view.snapshot)
	if len(population) == 0 {
		return okrInvalidf("active cycle %q has no series; nothing to authorize for collection", view.cycle)
	}
	populationData, err := okrEncode(population)
	if err != nil {
		return err
	}
	proof := collectionSourceProof{
		Version:           collectionSourceProofVersion,
		ContractDigest:    okrCanonicalDigest(okrCollectionContract()),
		PopulationDigest:  okrSHA256Hex(populationData),
		PopulationCount:   len(population),
		PopulationJSON:    string(populationData),
		CycleID:           view.cycle,
		CycleRevision:     view.cycleRev,
		ControlsRevision:  view.controlsRev,
		InputVerification: collectionInputDeclaredOnly,
		AuthorizedAt:      s.now().UTC(),
	}
	for attempt := 0; attempt < 3; attempt++ {
		record, err := s.get(ctx, okrStateCollection, collectionKey(b.Direction, b.Tenure))
		if err != nil {
			return err
		}
		if record == nil {
			return errOKRForbidden
		}
		current, err := okrDecode[collectionBinding](record)
		if err != nil {
			return err
		}
		if current.Task != b.Task || current.Generation != b.Generation ||
			current.Direction != b.Direction || current.Tenure != b.Tenure {
			return errOKRForbidden
		}
		current.Proof = proof
		// The binding lives under the "b/" sort range that reconcileCollections
		// scans. Preserve its existing sort key: passing nil would re-index the
		// record under an empty key and make the sweep miss the binding, which
		// can disarm the owned task as if the tenure were unknown.
		op, err := okrPut(okrStateCollection, collectionKey(b.Direction, b.Tenure), revisionOf(record), record.SortKey, current)
		if err != nil {
			return err
		}
		if err := s.commit(ctx, []modapi.RecordOperation{op}); err != nil {
			if errors.Is(err, errOKRConflict) {
				continue
			}
			return err
		}
		return nil
	}
	return errOKRConflict
}

// collectionSourceEvidence is the immutable per-run source record. It joins
// the committed artifact receipt with the source evidence the producer
// reported and the population manifest the run was authorized against, so a
// reviewer can trace every measured series back to its input reference.
type collectionSourceEvidence struct {
	DirectionID       string    `json:"direction_id"`
	TenureID          string    `json:"tenure_id"`
	CycleID           string    `json:"cycle_id"`
	ArtifactID        string    `json:"artifact_id"`
	OccurrenceID      string    `json:"occurrence_id"`
	Kind              string    `json:"kind"`
	SourceRef         string    `json:"source_ref"`
	MeasuredAt        time.Time `json:"measured_at"`
	MainCommit        string    `json:"main_commit,omitempty"`
	BaseCommit        string    `json:"base_commit,omitempty"`
	FileScope         string    `json:"file_scope,omitempty"`
	EnvFingerprint    string    `json:"env_fingerprint,omitempty"`
	SampleCount       int       `json:"sample_count,omitempty"`
	DefinitionVersion string    `json:"definition_version,omitempty"`
	Series            []string  `json:"series"`
	ContractDigest    string    `json:"contract_digest"`
	PopulationDigest  string    `json:"population_digest"`
	InputVerification string    `json:"input_verification"`
	RecordedAt        time.Time `json:"recorded_at"`
}

func okrSourceEvidencePrefix(direction, tenure, cycle string) []byte {
	return []byte("se/" + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/" + okrIDHash(cycle) + "/")
}

func okrSourceEvidenceKey(direction, tenure, cycle, artifactID string) string {
	return string(okrSourceEvidencePrefix(direction, tenure, cycle)) + okrIDHash(artifactID)
}

func okrSourceEvidenceSortKey(direction, tenure, cycle, artifactID string, measuredAt time.Time) []byte {
	return append(okrSourceEvidencePrefix(direction, tenure, cycle),
		[]byte(okrTimeKey(measuredAt)+"/"+okrIDHash(artifactID))...)
}

// newCollectionSourceEvidence builds the immutable per-run review record from
// the proof active for the admission. It is encoded into the artifact batch;
// a later proof change must never rewrite an already committed run.
func newCollectionSourceEvidence(
	ticket collectionAdmission,
	occurrenceID string,
	in okrwire.ArtifactIngestRequest,
	result okrwire.ArtifactIngestResult,
	recordedAt time.Time,
) collectionSourceEvidence {
	series := make([]string, 0, len(result.Results))
	for _, item := range result.Results {
		series = append(series, string(item.SeriesID))
	}
	sort.Strings(series)
	evidence := collectionSourceEvidence{
		DirectionID:       ticket.binding.Direction,
		TenureID:          ticket.binding.Tenure,
		CycleID:           ticket.cycle,
		ArtifactID:        string(result.ArtifactID),
		OccurrenceID:      occurrenceID,
		Kind:              string(in.Kind),
		SourceRef:         in.SourceRef,
		MeasuredAt:        in.MeasuredAt.UTC(),
		MainCommit:        in.MainCommit,
		BaseCommit:        in.BaseCommit,
		DefinitionVersion: in.DefinitionVersion,
		Series:            series,
		ContractDigest:    ticket.binding.Proof.ContractDigest,
		PopulationDigest:  ticket.binding.Proof.PopulationDigest,
		InputVerification: collectionInputDeclaredOnly,
		RecordedAt:        recordedAt,
	}
	if in.CodeScale != nil {
		evidence.FileScope = in.CodeScale.FileScope
	}
	if in.Benchmark != nil {
		evidence.EnvFingerprint = in.Benchmark.EnvFingerprint
		evidence.SampleCount = in.Benchmark.SampleCount
	}
	return evidence
}

func collectionSourceEvidenceOperation(evidence collectionSourceEvidence) (modapi.RecordOperation, error) {
	return okrPut(
		okrStateCollection,
		okrSourceEvidenceKey(evidence.DirectionID, evidence.TenureID, evidence.CycleID, evidence.ArtifactID),
		0,
		okrSourceEvidenceSortKey(evidence.DirectionID, evidence.TenureID, evidence.CycleID, evidence.ArtifactID, evidence.MeasuredAt),
		evidence,
	)
}

func okrStateCheck(key string, revision modapi.RecordRevision) modapi.RecordOperation {
	return modapi.RecordOperation{Op: modapi.RecordOpCheck, Collection: modapi.RecordCollection(okrStateCollection), Key: okrKey(key), Expected: revision}
}

// Only the scheduler adapter supplies the occurrence and admission. A report
// cannot select its own destination, receipt identity or mainline order.
// ingestBoundArtifact commits an artifact without an admission record.
func (s *okrStore) ingestBoundArtifact(ctx context.Context, ticket collectionAdmission, occurrence string, in okrwire.ArtifactIngestRequest) (okrwire.ArtifactIngestResult, error) {
	return s.ingestBoundArtifactWithAdmission(ctx, ticket, occurrence, in, nil)
}

// ingestBoundArtifactWithAdmission additionally commits the module admission
// state (manual request or merge event) in the same atomic batch as the
// artifact receipt.
func (s *okrStore) ingestBoundArtifactWithAdmission(ctx context.Context, ticket collectionAdmission, occurrence string, in okrwire.ArtifactIngestRequest, admission *boundAdmissionCommit) (okrwire.ArtifactIngestResult, error) {
	if strings.TrimSpace(occurrence) == "" || len(occurrence) > 256 || in.DirectionID != "" || in.TenureID != "" || in.CycleID != "" || in.MainlineOrder != nil || in.IdempotencyKey != "" || in.ArtifactID != "" {
		return okrwire.ArtifactIngestResult{}, errOKRForbidden
	}
	b := ticket.binding
	if b.Direction == "" || b.Tenure == "" || ticket.cycle == "" || ticket.activation == 0 {
		return okrwire.ArtifactIngestResult{}, errOKRForbidden
	}
	in.DirectionID = okrwire.DirectionID(b.Direction)
	in.TenureID = okrwire.TenureID(b.Tenure)
	in.CycleID = okrwire.CycleID(ticket.cycle)
	in.ArtifactID = okrwire.ArtifactID("bound-" + okrIDHash(ticket.cycle) + "-" + okrIDHash(b.Task) + "-" + okrIDHash(occurrence))
	return s.ingestArtifactWithAdmission(ctx, in, &ticket, occurrence, admission)
}
