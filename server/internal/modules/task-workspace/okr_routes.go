package taskworkspace

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

func okrRoutes(store *okrStore) []workspaceRoute {
	return []workspaceRoute{
		{"GET", "/okr/directions/{id}", serveWorkspace(store, func(r *http.Request) (okrwire.Board, error) {
			direction, err := okrPathDirection(r, "")
			if err != nil {
				return okrwire.Board{}, err
			}
			query := r.URL.Query()
			board, err := store.board(r.Context(), okrwire.DirectionQuery{
				DirectionID: direction,
				TenureID:    okrwire.TenureID(query.Get("tenure_id")),
			})
			if err != nil {
				return okrwire.Board{}, err
			}
			// The read-only ContextView is opt-in so the default board response and every Guidance context stay
			// compact and never carry raw fact rows. Pagination metadata only exists on this explicit read.
			if presentationEnabled(query.Get("presentation"), query.Get("view")) {
				page := 1
				if raw := query.Get("page"); raw != "" {
					parsed, parseErr := strconv.Atoi(raw)
					if parseErr != nil || parsed < 1 {
						return okrwire.Board{}, okrInvalidf("page must be a positive integer")
					}
					page = parsed
				}
				observationID := query.Get("observation_id")
				if err := store.attachPresentation(r.Context(), &board, observationID, page); err != nil {
					return okrwire.Board{}, err
				}
			}
			return board, nil
		})},
		{"POST", "/okr/directions/{id}/cycles", serveWorkspaceBody(store, okrCycleBodyLimit, func(r *http.Request, in okrwire.CycleSaveRequest) (okrwire.CycleSaveResult, error) {
			direction, err := okrPathDirection(r, in.DirectionID)
			if err != nil {
				return okrwire.CycleSaveResult{}, err
			}
			in.DirectionID = direction
			return store.saveCycle(r.Context(), in)
		})},
		{"PUT", "/okr/directions/{id}/controls", serveWorkspaceBody(store, okrControlsBodyLimit, func(r *http.Request, in okrwire.ControlsPatch) (okrwire.ControlsState, error) {
			direction, err := okrPathDirection(r, in.DirectionID)
			if err != nil {
				return okrwire.ControlsState{}, err
			}
			in.DirectionID = direction
			return store.setControls(r.Context(), in)
		})},
		{"POST", "/okr/directions/{id}/collection/authorize", serveWorkspace(store, func(r *http.Request) (okrwire.CollectionBindingView, error) {
			direction, err := okrPathDirection(r, "")
			if err != nil {
				return okrwire.CollectionBindingView{}, err
			}
			return store.authorizeCollection(r.Context(), string(direction), r.URL.Query().Get("tenure_id"))
		})},
		{"POST", "/okr/directions/{id}/collection/run", serveWorkspaceBody(store, okrControlsBodyLimit, func(r *http.Request, in okrwire.ManualCollectionRequest) (okrwire.CollectionRunResult, error) {
			direction, err := okrPathDirection(r, "")
			if err != nil {
				return okrwire.CollectionRunResult{}, err
			}
			return store.runCollection(r.Context(), string(direction), r.URL.Query().Get("tenure_id"), string(in.RequestID))
		})},
		{"POST", "/okr/directions/{id}/observations", serveWorkspaceBody(store, okrObservationBodyLimit, func(r *http.Request, in okrwire.ObservationWriteRequest) (okrwire.ObservationWriteResult, error) {
			direction, err := okrPathDirection(r, in.DirectionID)
			if err != nil {
				return okrwire.ObservationWriteResult{}, err
			}
			in.DirectionID = direction
			return store.recordObservation(r.Context(), in)
		})},
		{"POST", "/okr/directions/{id}/artifacts", serveWorkspaceBody(store, okrObservationBodyLimit, func(r *http.Request, in okrwire.ArtifactIngestRequest) (okrwire.ArtifactIngestResult, error) {
			direction, err := okrPathDirection(r, in.DirectionID)
			if err != nil {
				return okrwire.ArtifactIngestResult{}, err
			}
			in.DirectionID = direction
			return store.ingestArtifact(r.Context(), in)
		})},
		{"GET", "/okr/directions/{id}/history", serveWorkspace(store, func(r *http.Request) (okrwire.HistoryPage, error) {
			direction, err := okrPathDirection(r, "")
			if err != nil {
				return okrwire.HistoryPage{}, err
			}
			query := r.URL.Query()
			limit := okrHistoryDefaultLimit
			if raw := query.Get("limit"); raw != "" {
				parsed, err := strconv.Atoi(raw)
				if err != nil || parsed < 1 {
					return okrwire.HistoryPage{}, okrInvalidf("limit must be a positive integer")
				}
				if parsed > okrHistoryMaxLimit {
					parsed = okrHistoryMaxLimit
				}
				limit = parsed
			}
			return store.history(r.Context(), string(direction), query.Get("tenure_id"), query.Get("cycle_id"),
				query.Get("series_id"), query.Get("cursor"), limit)
		})},
		{"GET", "/okr/directions/{id}/guidance", serveWorkspace(store, func(r *http.Request) (okrwire.GuidanceStatus, error) {
			direction, err := okrPathDirection(r, "")
			if err != nil {
				return okrwire.GuidanceStatus{}, err
			}
			return store.guidance(r.Context(), okrwire.DirectionQuery{
				DirectionID: direction,
				TenureID:    okrwire.TenureID(r.URL.Query().Get("tenure_id")),
			})
		})},
		{"POST", "/okr/directions/{id}/proposals", serveWorkspaceBody(store, okrGuidanceBodyLimit, func(r *http.Request, in okrwire.ProposalRequest) (okrwire.ProposalResult, error) {
			direction, err := okrPathDirection(r, in.DirectionID)
			if err != nil {
				return okrwire.ProposalResult{}, err
			}
			in.DirectionID = direction
			return store.propose(r.Context(), in)
		})},
		{"POST", "/okr/directions/{id}/proposals/{proposal_id}/decide", serveWorkspaceBody(store, okrGuidanceBodyLimit, func(r *http.Request, in okrwire.DecisionRequest) (okrwire.DecisionResult, error) {
			direction, err := okrPathDirection(r, in.DirectionID)
			if err != nil {
				return okrwire.DecisionResult{}, err
			}
			proposalID := okrwire.ProposalID(r.PathValue("proposal_id"))
			if proposalID != "" && proposalID != "current" && proposalID != "-" {
				if in.ProposalID != "" && in.ProposalID != proposalID {
					return okrwire.DecisionResult{}, okrInvalidf("proposal id in the body does not match the path")
				}
				in.ProposalID = proposalID
			}
			in.DirectionID = direction
			return store.decide(r.Context(), in)
		})},
		{"POST", "/okr/directions/{id}/cycles/{cycle_id}/rollover", serveWorkspaceBody(store, okrGuidanceBodyLimit, func(r *http.Request, in okrwire.RolloverRequest) (okrwire.RolloverResult, error) {
			direction, err := okrPathDirection(r, in.DirectionID)
			if err != nil {
				return okrwire.RolloverResult{}, err
			}
			cycleID := okrwire.CycleID(r.PathValue("cycle_id"))
			if in.CycleID != "" && in.CycleID != cycleID {
				return okrwire.RolloverResult{}, okrInvalidf("cycle id in the body does not match the path")
			}
			in.DirectionID = direction
			in.CycleID = cycleID
			return store.rollover(r.Context(), in)
		})},
		{"POST", "/okr/directions/{id}/guidance/unmute", serveWorkspaceBody(store, okrGuidanceBodyLimit, func(r *http.Request, in okrwire.DecisionRequest) (okrwire.DecisionResult, error) {
			direction, err := okrPathDirection(r, in.DirectionID)
			if err != nil {
				return okrwire.DecisionResult{}, err
			}
			in.DirectionID = direction
			in.Unmute = true
			return store.decide(r.Context(), in)
		})},
		{"POST", "/okr/directions/{id}/guidance", serveWorkspaceBody(store, okrGuidanceBodyLimit, func(r *http.Request, in okrwire.DecisionRequest) (okrwire.DecisionResult, error) {
			direction, err := okrPathDirection(r, in.DirectionID)
			if err != nil {
				return okrwire.DecisionResult{}, err
			}
			in.DirectionID = direction
			in.Unmute = true
			return store.decide(r.Context(), in)
		})},
	}
}

func okrPathDirection(r *http.Request, body okrwire.DirectionID) (okrwire.DirectionID, error) {
	path := okrwire.DirectionID(r.PathValue("id"))
	if path == "" {
		return "", okrInvalidf("direction id is required")
	}
	if body != "" && body != path {
		return "", okrInvalidf("direction id in the body does not match the path")
	}
	return path, nil
}

// WriteError keeps the HTTP statuses predictable: stale versions and idempotency mismatches are conflicts, missing
// cycles are 404, disabled permissions are 403, and a host without record storage is 503.
func (s *okrStore) WriteError(w http.ResponseWriter, err error) {
	var problem *okrwire.GuidanceProblem
	if errors.As(err, &problem) {
		status := http.StatusBadRequest
		switch problem.Code {
		case okrwire.ReasonDirectionNotFound:
			status = http.StatusNotFound
		case okrwire.ReasonMuted:
			status = http.StatusForbidden
		case okrwire.ReasonDirectionEnded, okrwire.ReasonCooldown, okrwire.ReasonProposalNotFound,
			okrwire.ReasonProposalStale, okrwire.ReasonProposalExpired, okrwire.ReasonProposalNotActive,
			okrwire.ReasonBaselineChanged, okrwire.ReasonCycleChanged, okrwire.ReasonIdempotencyConflict:
			status = http.StatusConflict
		case okrwire.ReasonUnavailable:
			status = http.StatusServiceUnavailable
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(problem)
		return
	}
	status := http.StatusInternalServerError
	switch {
	case errors.Is(err, errOKRUnavailable), errors.Is(err, modapi.ErrRecordUnavailable), errors.Is(err, modapi.ErrRecordBusy):
		status = http.StatusServiceUnavailable
	case errors.Is(err, errOKRNotFound):
		status = http.StatusNotFound
	case errors.Is(err, errOKRForbidden):
		status = http.StatusForbidden
	case errors.Is(err, errOKRConflict), errors.Is(err, modapi.ErrRecordConflict), errors.Is(err, modapi.ErrOwnedRunBusy):
		status = http.StatusConflict
	case errors.Is(err, errOKRInvalid), errors.Is(err, modapi.ErrRecordInvalid), errors.Is(err, modapi.ErrRecordCursor), errors.Is(err, modapi.ErrRecordQuota):
		status = http.StatusBadRequest
	}
	if status >= http.StatusInternalServerError {
		http.Error(w, http.StatusText(status), status)
		return
	}
	http.Error(w, err.Error(), status)
}
