package taskworkspace

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

// okrPresentationKeyPrefix stores lead presentation layouts in okr_state under the "pv/" prefix, separate from
// cycles, controls, protection, guidance and receipts. The layout has its own optimistic revision.
const okrPresentationKeyPrefix = "pv/"

type okrLayoutRecord struct {
	DirectionID         string                   `json:"direction_id"`
	TenureID            string                   `json:"tenure_id"`
	SchemaVersion       string                   `json:"schema_version"`
	ContractFingerprint string                   `json:"contract_fingerprint"`
	Spec                okrwire.PresentationSpec `json:"spec"`
	Revision            uint64                   `json:"revision"`
	CreatedAt           time.Time                `json:"created_at"`
	UpdatedAt           time.Time                `json:"updated_at"`
}

func okrPresentationKey(direction, tenure string) string {
	return okrPresentationKeyPrefix + okrIDHash(direction) + "/" + okrIDHash(tenure)
}

func okrPresentationSortKey(direction, tenure string) []byte {
	return []byte(okrPresentationKey(direction, tenure))
}

// presentationEnabled recognizes the explicit read opt-in. Anything else (including a bare presentation=0) keeps
// the compact board response.
func presentationEnabled(presentation, view string) bool {
	return presentation == "view" || view == "1" || view == "true"
}

func (s *okrStore) presentationRecord(ctx context.Context, direction, tenure string) (*okrLayoutRecord, modapi.RecordRevision, error) {
	record, err := s.get(ctx, okrStateCollection, okrPresentationKey(direction, tenure))
	if err != nil || record == nil {
		return nil, 0, err
	}
	layout, err := okrDecode[okrLayoutRecord](record)
	if err != nil {
		return nil, 0, err
	}
	return &layout, modapi.RecordRevision(record.Revision), nil
}

type okrPresentationWrite struct {
	DirectionID      okrwire.DirectionID
	TenureID         okrwire.TenureID
	ExpectedRevision uint64
	Spec             okrwire.PresentationSpec
}

func (l *okrLayoutRecord) view() okrwire.PresentationLayout {
	return okrwire.PresentationLayout{
		DirectionID:         okrwire.DirectionID(l.DirectionID),
		TenureID:            okrwire.TenureID(l.TenureID),
		SchemaVersion:       l.SchemaVersion,
		ContractFingerprint: l.ContractFingerprint,
		Spec:                l.Spec,
		Revision:            l.Revision,
		UpdatedAt:           l.UpdatedAt,
	}
}

// writePresentation publishes (creating=false replacement) a validated layout under the resolved lead tenure. The
// FactSpec is resolved and fingerprinted at write time, so a lead can only reference columns of a registered
// contract and the stored fingerprint can later invalidate the layout when the contract changes.
func (s *okrStore) writePresentation(ctx context.Context, in okrPresentationWrite, tenure string, creating bool) (okrwire.PresentationLayout, error) {
	if err := s.ready(); err != nil {
		return okrwire.PresentationLayout{}, err
	}
	direction := string(in.DirectionID)
	spec, err := s.resolveFactContract(ctx, direction, in.Spec.SchemaVersion)
	if err != nil {
		return okrwire.PresentationLayout{}, err
	}
	if err := okr.ValidatePresentationSpec(spec, in.Spec); err != nil {
		return okrwire.PresentationLayout{}, okrInvalidf("%v", err)
	}
	fingerprint, err := okr.FactContractFingerprint(spec, "", "")
	if err != nil {
		return okrwire.PresentationLayout{}, okrInvalidf("%v", err)
	}

	existing, engineRev, err := s.presentationRecord(ctx, direction, tenure)
	if err != nil {
		return okrwire.PresentationLayout{}, err
	}
	if creating {
		if existing != nil {
			return okrwire.PresentationLayout{}, okrConflictf("presentation layout already exists at revision %d; update it in place", existing.Revision)
		}
		if in.ExpectedRevision != 0 {
			return okrwire.PresentationLayout{}, okrConflictf("expected_revision must be 0 when publishing a new layout")
		}
	} else {
		if existing == nil {
			return okrwire.PresentationLayout{}, okrNotFoundf("no presentation layout exists for this direction; publish one first")
		}
		if in.ExpectedRevision == 0 || in.ExpectedRevision != existing.Revision {
			return okrwire.PresentationLayout{}, okrConflictf("presentation revision %d does not match expected %d", existing.Revision, in.ExpectedRevision)
		}
	}

	now := s.now().UTC()
	record := okrLayoutRecord{
		DirectionID:         direction,
		TenureID:            tenure,
		SchemaVersion:       in.Spec.SchemaVersion,
		ContractFingerprint: fingerprint,
		Spec:                in.Spec,
		Revision:            1,
		CreatedAt:           now,
		UpdatedAt:           now,
	}
	if existing != nil {
		record.Revision = existing.Revision + 1
		record.CreatedAt = existing.CreatedAt
	}
	op, err := okrPut(okrStateCollection, okrPresentationKey(direction, tenure), engineRev,
		okrPresentationSortKey(direction, tenure), record)
	if err != nil {
		return okrwire.PresentationLayout{}, err
	}
	if err := s.commit(ctx, []modapi.RecordOperation{op}); err != nil {
		if errors.Is(err, errOKRConflict) {
			return okrwire.PresentationLayout{}, okrConflictf("concurrent presentation update; reload the current revision")
		}
		return okrwire.PresentationLayout{}, err
	}
	return record.view(), nil
}

// clearPresentation removes the layout. It is idempotent: clearing an already absent layout succeeds and reports
// revision 0. A nonzero expected revision must match the current layout revision.
func (s *okrStore) clearPresentation(ctx context.Context, direction, tenure string, expected uint64) (okrwire.PresentationLayout, error) {
	if err := s.ready(); err != nil {
		return okrwire.PresentationLayout{}, err
	}
	existing, engineRev, err := s.presentationRecord(ctx, direction, tenure)
	if err != nil {
		return okrwire.PresentationLayout{}, err
	}
	if existing == nil {
		return okrwire.PresentationLayout{
			DirectionID: okrwire.DirectionID(direction),
			TenureID:    okrwire.TenureID(tenure),
			Revision:    0,
		}, nil
	}
	if expected != 0 && expected != existing.Revision {
		return okrwire.PresentationLayout{}, okrConflictf("presentation revision %d does not match expected %d", existing.Revision, expected)
	}
	op := okrRemove(okrStateCollection, okrPresentationKey(direction, tenure), engineRev)
	if err := s.commit(ctx, []modapi.RecordOperation{op}); err != nil {
		if errors.Is(err, errOKRConflict) {
			return okrwire.PresentationLayout{}, okrConflictf("concurrent presentation clear; reload the current revision")
		}
		return okrwire.PresentationLayout{}, err
	}
	return okrwire.PresentationLayout{
		DirectionID: okrwire.DirectionID(direction),
		TenureID:    okrwire.TenureID(tenure),
		Revision:    0,
	}, nil
}

// presentationSeriesIndex maps every board series' authoritative current observation to its state for the read
// coherence and freshness checks.
func presentationSeriesIndex(board *okrwire.Board) map[okrwire.ObservationID]okrwire.SeriesState {
	index := map[okrwire.ObservationID]okrwire.SeriesState{}
	for _, metric := range board.Metrics {
		for _, state := range metric.Series {
			if state.CurrentObservationID != "" {
				index[state.CurrentObservationID] = state
			}
		}
	}
	return index
}

// attachPresentation fills board.Presentation only for the explicitly opt-in read. Every page is projected from the
// single FactSnapshot referenced by one authoritative CurrentObservationID (or by the observation identity echoed
// from the first page), so pagination can never cross batches. Any contract or index mismatch degrades to the
// authoritative scalar board with a status instead of leaking or mixing fact rows.
func (s *okrStore) attachPresentation(ctx context.Context, board *okrwire.Board, observationID string, page int) error {
	direction := string(board.DirectionID)
	tenure := string(board.TenureID)
	layout, _, err := s.presentationRecord(ctx, direction, tenure)
	if err != nil {
		return err
	}
	if layout == nil {
		board.Presentation = &okrwire.PresentationView{Status: okrwire.PresentationUnconfigured}
		return nil
	}

	// Re-check the registered contract at read time. A spec change invalidates the stored layout even when the
	// lead has not republished it.
	spec, err := s.resolveFactContract(ctx, direction, layout.SchemaVersion)
	if err != nil {
		board.Presentation = &okrwire.PresentationView{
			Status: okrwire.PresentationContractChanged, Reason: err.Error(),
			LayoutRevision: layout.Revision, SchemaVersion: layout.SchemaVersion,
		}
		return nil
	}
	fingerprint, err := okr.FactContractFingerprint(spec, "", "")
	if err != nil {
		return err
	}
	if fingerprint != layout.ContractFingerprint {
		board.Presentation = &okrwire.PresentationView{
			Status:         okrwire.PresentationContractChanged,
			Reason:         "the fact contract changed after this layout was published",
			LayoutRevision: layout.Revision, SchemaVersion: layout.SchemaVersion,
			ContractFingerprint: layout.ContractFingerprint,
		}
		return nil
	}

	cycleID := ""
	if board.Cycle != nil {
		cycleID = string(board.Cycle.Cycle.ID)
	}
	seriesIndex := presentationSeriesIndex(board)

	var snapshot *okrFactSnapshot
	var anchorID okrwire.ObservationID
	sawConflict := false
	explicitObservation := observationID != ""
	if explicitObservation {
		anchorID = okrwire.ObservationID(observationID)
		snapshot, err = s.loadFactSnapshotByObservation(ctx, direction, tenure, cycleID, anchorID)
		if err != nil {
			if errors.Is(err, errOKRConflict) {
				board.Presentation = &okrwire.PresentationView{
					Status: okrwire.PresentationCoherenceConflict, Reason: err.Error(),
					LayoutRevision: layout.Revision, SchemaVersion: layout.SchemaVersion,
					ContractFingerprint: fingerprint, ObservationID: anchorID,
				}
				return nil
			}
			return err
		}
		if snapshot == nil {
			board.Presentation = &okrwire.PresentationView{
				Status:         okrwire.PresentationCoherenceConflict,
				Reason:         "the requested observation has no same-batch fact snapshot",
				LayoutRevision: layout.Revision, SchemaVersion: layout.SchemaVersion,
				ContractFingerprint: fingerprint, ObservationID: anchorID,
			}
			return nil
		}
	} else {
		for _, metric := range board.Metrics {
			for _, state := range metric.Series {
				if state.CurrentObservationID == "" {
					continue
				}
				candidate, loadErr := s.loadCurrentFactSnapshot(ctx, direction, tenure, cycleID, state)
				if loadErr != nil {
					if errors.Is(loadErr, errOKRConflict) {
						sawConflict = true
						continue
					}
					return loadErr
				}
				if candidate == nil || candidate.Report == nil ||
					candidate.Report.SchemaVersion != layout.SchemaVersion {
					continue
				}
				snapshot = candidate
				anchorID = state.CurrentObservationID
				break
			}
			if snapshot != nil {
				break
			}
		}
	}

	if snapshot == nil {
		if sawConflict {
			board.Presentation = &okrwire.PresentationView{
				Status:         okrwire.PresentationCoherenceConflict,
				LayoutRevision: layout.Revision, SchemaVersion: layout.SchemaVersion,
				ContractFingerprint: fingerprint,
			}
			return nil
		}
		board.Presentation = &okrwire.PresentationView{
			Status:         okrwire.PresentationNoFacts,
			LayoutRevision: layout.Revision, SchemaVersion: layout.SchemaVersion,
			ContractFingerprint: fingerprint,
		}
		return nil
	}
	if snapshot.FactSet == nil || snapshot.FactSet.ContractFingerprint != fingerprint ||
		snapshot.Report.SchemaVersion != layout.SchemaVersion {
		board.Presentation = &okrwire.PresentationView{
			Status:         okrwire.PresentationContractChanged,
			Reason:         "the current fact batch was reduced under a different contract",
			LayoutRevision: layout.Revision, SchemaVersion: layout.SchemaVersion,
			ContractFingerprint: fingerprint, ObservationID: anchorID, FactDigest: snapshot.Digest,
		}
		return nil
	}
	if len(snapshot.Report.Rows) == 0 {
		board.Presentation = &okrwire.PresentationView{
			Status:         okrwire.PresentationNoFacts,
			LayoutRevision: layout.Revision, SchemaVersion: layout.SchemaVersion,
			ContractFingerprint: fingerprint, ObservationID: anchorID, FactDigest: snapshot.Digest,
		}
		return nil
	}

	raw, total, pageSize, projectErr := okr.ProjectPresentation(spec, layout.Spec, snapshot.Report.Rows, page)
	if projectErr != nil {
		if errors.Is(projectErr, okr.ErrPresentationNoReadings) {
			board.Presentation = &okrwire.PresentationView{
				Status: okrwire.PresentationNoFacts, Reason: projectErr.Error(),
				LayoutRevision: layout.Revision, SchemaVersion: layout.SchemaVersion,
				ContractFingerprint: fingerprint, ObservationID: anchorID, FactDigest: snapshot.Digest,
				MeasuredAt: snapshot.MeasuredAt, Kind: layout.Spec.Kind,
				Page: page, PageSize: pageSize, TotalRows: total,
			}
			return nil
		}
		return okrInvalidf("%v", projectErr)
	}
	validated, validateErr := modapi.ParseReadOnlyContextView(raw)
	if validateErr != nil {
		board.Presentation = &okrwire.PresentationView{
			Status: okrwire.PresentationViewTooLarge, Reason: validateErr.Error(),
			LayoutRevision: layout.Revision, SchemaVersion: layout.SchemaVersion,
			ContractFingerprint: fingerprint, ObservationID: anchorID, FactDigest: snapshot.Digest,
			MeasuredAt: snapshot.MeasuredAt, Kind: layout.Spec.Kind,
			Page: page, PageSize: pageSize, TotalRows: total,
		}
		return nil
	}

	view := &okrwire.PresentationView{
		Status:         okrwire.PresentationActive,
		LayoutRevision: layout.Revision, SchemaVersion: layout.SchemaVersion,
		ContractFingerprint: fingerprint, ObservationID: anchorID, FactDigest: snapshot.Digest,
		MeasuredAt: snapshot.MeasuredAt, Kind: layout.Spec.Kind,
		Page: page, PageSize: pageSize, TotalRows: total,
		View: validated,
	}
	if page*pageSize < total {
		view.HasMore = true
	}
	if state, ok := seriesIndex[anchorID]; ok {
		fresh := state
		okrApplyFreshness(&fresh, board.Controls.CollectionAuthorized, s.now().UTC())
		view.FreshnessState = fresh.FreshnessState
	}
	board.Presentation = view
	return nil
}
