package taskworkspace

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

// Manual collection admission lives in the okr_state collection so its
// compare-and-swap revisions and the ledger batch share the same store. The
// prefixes are scoped to one direction tenure; request ids are opaque and
// never select a task, script or destination.
const (
	okrManualPrefix     = "m/"
	okrManualIDMaxLen   = 128
	okrManualBusyReason = "already_running"
)

type manualCollectionRequest struct {
	DirectionID string    `json:"direction_id"`
	TenureID    string    `json:"tenure_id"`
	RequestID   string    `json:"request_id"`
	State       string    `json:"state"`
	RunID       string    `json:"run_id,omitempty"`
	Reason      string    `json:"reason,omitempty"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// okrCollectorDirectory is the canonical node directory the reviewed program
// runs in. It always exists on a POSIX node; the program itself decides what
// collector input to read and never inherits the hub environment.
const okrCollectorDirectory = "/"

// okrCollectorBinary is the trusted, node-local report producer. The module
// fixes this contract; the owner reviews the exact scope through the approval
// card. A missing producer exits non-zero and therefore never commits a
// measurement.
const okrCollectorBinary = "/usr/local/lib/persona/okr-collector"

// okrCollectorSource is the immutable reviewed program. It execs the trusted
// collector with the binding's cycle context and requires its json_v1 report
// on stdout. No model, network or hub credential is involved.
const okrCollectorSource = `#!/bin/sh
set -eu
if [ ! -x "` + okrCollectorBinary + `" ]; then
	echo "okr collector is not installed on this node" >&2
	exit 127
fi
exec "` + okrCollectorBinary + `" "$@"
`

func okrManualKey(direction, tenure, requestID string) string {
	return okrManualPrefix + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/" + okrIDHash(requestID)
}

func okrManualPrefixFor(direction, tenure string) []byte {
	return []byte(okrManualPrefix + okrIDHash(direction) + "/" + okrIDHash(tenure) + "/")
}

func okrManualSortKey(direction, tenure, requestID string, at time.Time) []byte {
	prefix := okrManualPrefixFor(direction, tenure)
	return append(prefix, []byte(okrTimeKey(at)+"/"+okrIDHash(requestID))...)
}

func validManualRequestID(id string) bool {
	if id == "" || len(id) > okrManualIDMaxLen {
		return false
	}
	for _, r := range id {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// okrCollectorSpec is the fixed reviewed scope for every binding. The pinned
// machine is resolved by the manager from its configured executor; the module
// cannot name another destination.
func okrCollectorSpec() modapi.CollectorSpec {
	return modapi.CollectorSpec{
		AllowManual: true,
		// The owner review card shows this single event source and binds it to
		// the immutable grant; manual approval alone never implies it.
		EventSource: mergeCollectionEvent,
		Directory:   okrCollectorDirectory,
		Program: modapi.ScheduledScript{
			Interpreter:    "/bin/sh",
			Source:         okrCollectorSource,
			Directory:      okrCollectorDirectory,
			TimeoutSeconds: 120,
			Output:         modapi.ScriptJSON,
		},
	}
}

// authorizeCollection presents the owner card for the fixed collector scope
// on the bound task. Collection permission and the live tenure are required
// first; a live consumer alone never grants script execution.
func (s *okrStore) authorizeCollection(ctx context.Context, direction, requestedTenure string) (okrwire.CollectionBindingView, error) {
	if err := s.ready(); err != nil {
		return okrwire.CollectionBindingView{}, err
	}
	if s.owned == nil {
		return okrwire.CollectionBindingView{}, modapi.ErrScheduleUnavailable
	}
	tenure, err := s.resolveTenure(ctx, direction, requestedTenure)
	if err != nil {
		return okrwire.CollectionBindingView{}, err
	}
	if _, _, err := s.admitCollectionWithCycle(ctx, direction, tenure); err != nil {
		return okrwire.CollectionBindingView{}, err
	}
	key := collectionKey(direction, tenure)
	if _, err := s.owned.AuthorizeCollector(ctx, key, okrCollectorSpec()); err != nil {
		return okrwire.CollectionBindingView{}, err
	}
	// Fix the reviewed source contract and the cycle population manifest into
	// the binding only after the owner approves the collector scope.
	ticket, view, err := s.admitCollectionWithCycle(ctx, direction, tenure)
	if err != nil {
		return okrwire.CollectionBindingView{}, err
	}
	if err := s.stampCollectionProof(ctx, ticket.binding, view); err != nil {
		return okrwire.CollectionBindingView{}, err
	}
	board, err := s.board(ctx, okrwire.DirectionQuery{
		DirectionID: okrwire.DirectionID(direction),
		TenureID:    okrwire.TenureID(tenure),
	})
	if err != nil {
		return okrwire.CollectionBindingView{}, err
	}
	if board.CollectionBinding == nil {
		return okrwire.CollectionBindingView{State: okrwire.BindingUnavailable}, nil
	}
	return *board.CollectionBinding, nil
}

// runCollection admits one idempotent manual request and drives the owned
// task synchronously. The scheduler callback moves the request to execution;
// the artifact consumer commits it atomically with the receipt.
func (s *okrStore) runCollection(ctx context.Context, direction, requestedTenure, requestID string) (okrwire.CollectionRunResult, error) {
	if err := s.ready(); err != nil {
		return okrwire.CollectionRunResult{}, err
	}
	if s.owned == nil {
		return okrwire.CollectionRunResult{}, modapi.ErrScheduleUnavailable
	}
	if !validManualRequestID(requestID) {
		return okrwire.CollectionRunResult{}, okrInvalidf("request_id is required and must be at most %d characters", okrManualIDMaxLen)
	}
	tenure, err := s.resolveTenure(ctx, direction, requestedTenure)
	if err != nil {
		return okrwire.CollectionRunResult{}, err
	}
	ticket, view, err := s.admitCollectionWithCycle(ctx, direction, tenure)
	if err != nil {
		return okrwire.CollectionRunResult{}, err
	}
	if err := s.verifyCollectionProof(ticket.binding, view); err != nil {
		return okrwire.CollectionRunResult{}, err
	}
	if !ticket.collector.Approved || !ticket.collector.AllowManual {
		return okrwire.CollectionRunResult{}, errOKRForbidden
	}
	key := collectionKey(direction, tenure)

	existing, err := s.loadManualRequest(ctx, direction, tenure, requestID)
	if err != nil {
		return okrwire.CollectionRunResult{}, err
	}
	if existing != nil {
		return s.manualRunResult(ctx, direction, tenure, *existing), nil
	}

	// Coalesce a concurrent click with a different identity while one
	// request is still admitted. The scheduler lock is the second gate.
	if active, err := s.latestActiveManualRequest(ctx, direction, tenure); err != nil {
		return okrwire.CollectionRunResult{}, err
	} else if active != nil {
		return s.manualRunResult(ctx, direction, tenure, *active), nil
	}

	now := s.now().UTC()
	request := manualCollectionRequest{
		DirectionID: direction,
		TenureID:    tenure,
		RequestID:   requestID,
		State:       modapi.ManualStateAccepted,
		UpdatedAt:   now,
	}
	if err := s.putManualRequest(ctx, request, 0); err != nil {
		if !errors.Is(err, errOKRConflict) {
			return okrwire.CollectionRunResult{}, err
		}
		// A racing click with the same id won; replay its durable state.
		current, loadErr := s.loadManualRequest(ctx, direction, tenure, requestID)
		if loadErr != nil {
			return okrwire.CollectionRunResult{}, loadErr
		}
		if current == nil {
			return okrwire.CollectionRunResult{}, errOKRConflict
		}
		return s.manualRunResult(ctx, direction, tenure, *current), nil
	}

	run, runErr := s.owned.RunOwnedManual(ctx, key, requestID)
	if runErr != nil {
		switch {
		case errors.Is(runErr, modapi.ErrOwnedRunBusy):
			// Another occurrence owns the task; close this admission as
			// failed without claiming an execution or a measurement.
			_ = s.terminalizeManualRequest(ctx, direction, tenure, requestID,
				modapi.ManualStateFailed, okrManualBusyReason)
			return okrwire.CollectionRunResult{
				RequestID: okrwire.ManualRequestID(requestID), State: modapi.ManualStateFailed, Reason: okrManualBusyReason,
			}, nil
		case run.Unknown || isUnknownRunError(runErr):
			// The node outcome is unknown; the request stays closed as unknown
			// and the same identity is never executed twice.
			reason := manualFailureReason(runErr)
			_ = s.terminalizeManualRequest(ctx, direction, tenure, requestID,
				modapi.ManualStateUnknown, reason)
			return okrwire.CollectionRunResult{
				RequestID: okrwire.ManualRequestID(requestID), State: modapi.ManualStateUnknown, Reason: reason,
			}, nil
		case errors.Is(runErr, modapi.ErrScheduleNotEligible) || errors.Is(runErr, errOKRForbidden):
			// Stale view, revoked grant, unloaded slot or expired tenure.
			_ = s.terminalizeManualRequest(ctx, direction, tenure, requestID,
				modapi.ManualStateFailed, "not_eligible")
			return okrwire.CollectionRunResult{
				RequestID: okrwire.ManualRequestID(requestID), State: modapi.ManualStateFailed, Reason: "not_eligible",
			}, nil
		default:
			reason := manualFailureReason(runErr)
			_ = s.terminalizeManualRequest(ctx, direction, tenure, requestID,
				modapi.ManualStateFailed, reason)
			return okrwire.CollectionRunResult{
				RequestID: okrwire.ManualRequestID(requestID), State: modapi.ManualStateFailed, Reason: reason,
			}, nil
		}
	}

	committed, err := s.loadManualRequest(ctx, direction, tenure, requestID)
	if err != nil {
		return okrwire.CollectionRunResult{}, err
	}
	if committed == nil {
		return okrwire.CollectionRunResult{RequestID: okrwire.ManualRequestID(requestID), State: modapi.ManualStateUnknown}, nil
	}
	return s.manualRunResult(ctx, direction, tenure, *committed), nil
}

func manualFailureReason(err error) string {
	switch {
	case errors.Is(err, modapi.ErrScheduleNotEligible):
		return "not_eligible"
	case errors.Is(err, modapi.ErrOwnedRunBusy):
		return okrManualBusyReason
	default:
		return "execution_failed"
	}
}

// isUnknownRunError reports a lost node acknowledgement without exposing
// transport text. The request stays open as unknown and is never re-executed
// under the same identity.
func isUnknownRunError(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "unknown") || errors.Is(err, modapi.ErrScheduleUnavailable))
}

func (s *okrStore) manualRunResult(ctx context.Context, direction, tenure string, request manualCollectionRequest) okrwire.CollectionRunResult {
	result := okrwire.CollectionRunResult{
		RequestID: okrwire.ManualRequestID(request.RequestID),
		State:     request.State,
		Reason:    request.Reason,
	}
	if request.State == modapi.ManualStateCommitted {
		if measured, err := s.latestBoundMeasuredAt(ctx, direction, tenure); err == nil {
			result.LastMeasuredAt = measured
		}
	}
	return result
}

func (s *okrStore) loadManualRequest(ctx context.Context, direction, tenure, requestID string) (*manualCollectionRequest, error) {
	record, err := s.get(ctx, okrStateCollection, okrManualKey(direction, tenure, requestID))
	if err != nil || record == nil {
		return nil, err
	}
	request, err := okrDecode[manualCollectionRequest](record)
	if err != nil {
		return nil, err
	}
	if request.DirectionID != direction || request.TenureID != tenure || request.RequestID != requestID {
		return nil, errOKRForbidden
	}
	return &request, nil
}

func (s *okrStore) putManualRequest(ctx context.Context, request manualCollectionRequest, expected modapi.RecordRevision) error {
	op, err := okrPut(okrStateCollection, okrManualKey(request.DirectionID, request.TenureID, request.RequestID),
		expected, okrManualSortKey(request.DirectionID, request.TenureID, request.RequestID, request.UpdatedAt), request)
	if err != nil {
		return err
	}
	return s.commit(ctx, []modapi.RecordOperation{op})
}

// latestActiveManualRequest returns the newest non-terminal admission. The
// bounded descending scan is the coalescing point for concurrent clicks with
// different ids.
func (s *okrStore) latestActiveManualRequest(ctx context.Context, direction, tenure string) (*manualCollectionRequest, error) {
	prefix := okrManualPrefixFor(direction, tenure)
	page, err := s.scanPage(ctx, modapi.RecordScanQuery{
		Collection: modapi.RecordCollection(okrStateCollection),
		Order:      modapi.RecordScanSortDesc,
		Lower:      prefix,
		Upper:      okrPrefixEnd(prefix),
		Limit:      20,
	})
	if err != nil {
		return nil, err
	}
	for i := range page.Records {
		request, err := okrDecode[manualCollectionRequest](&page.Records[i])
		if err != nil {
			return nil, err
		}
		if request.DirectionID != direction || request.TenureID != tenure {
			continue
		}
		if request.State == modapi.ManualStateAccepted || request.State == modapi.ManualStateExecution {
			copy := request
			return &copy, nil
		}
	}
	return nil, nil
}

// markManualExecution transitions accepted -> execution after the scheduler
// has passed every authority check and before the node RPC. A retry carrying
// the same stable run id is idempotent; any terminal state refuses execution.
func (s *okrStore) markManualExecution(ctx context.Context, b collectionBinding, occurrence modapi.ScheduleOccurrence) error {
	requestID := string(occurrence.RequestID)
	request, err := s.loadManualRequest(ctx, b.Direction, b.Tenure, requestID)
	if err != nil {
		return err
	}
	if request == nil {
		return modapi.ErrScheduleNotEligible
	}
	switch request.State {
	case modapi.ManualStateExecution:
		if request.RunID == string(occurrence.RunID) {
			return nil
		}
		return errOKRConflict
	case modapi.ManualStateAccepted:
	default:
		return modapi.ErrScheduleNotEligible
	}
	request.State = modapi.ManualStateExecution
	request.RunID = string(occurrence.RunID)
	request.UpdatedAt = s.now().UTC()
	for attempt := 0; attempt < 3; attempt++ {
		record, err := s.get(ctx, okrStateCollection, okrManualKey(b.Direction, b.Tenure, requestID))
		if err != nil {
			return err
		}
		if record == nil {
			return modapi.ErrScheduleNotEligible
		}
		expected := revisionOf(record)
		op, err := okrPut(okrStateCollection, okrManualKey(b.Direction, b.Tenure, requestID), expected,
			okrManualSortKey(b.Direction, b.Tenure, requestID, request.UpdatedAt), request)
		if err != nil {
			return err
		}
		if err := s.commit(ctx, []modapi.RecordOperation{op}); err != nil {
			if errors.Is(err, errOKRConflict) {
				// Another writer advanced the same request; reload and decide.
				current, loadErr := s.loadManualRequest(ctx, b.Direction, b.Tenure, requestID)
				if loadErr != nil {
					return loadErr
				}
				if current == nil {
					return modapi.ErrScheduleNotEligible
				}
				if current.State == modapi.ManualStateExecution && current.RunID == string(occurrence.RunID) {
					return nil
				}
				if current.State == modapi.ManualStateAccepted {
					continue
				}
				return modapi.ErrScheduleNotEligible
			}
			return err
		}
		return nil
	}
	return errOKRConflict
}

// terminalizeManualRequest closes an admission only while it is still
// accepted or execution. A committed request is never downgraded.
func (s *okrStore) terminalizeManualRequest(ctx context.Context, direction, tenure, requestID, state, reason string) error {
	for attempt := 0; attempt < 3; attempt++ {
		request, err := s.loadManualRequest(ctx, direction, tenure, requestID)
		if err != nil || request == nil {
			return err
		}
		if request.State == modapi.ManualStateCommitted {
			return nil
		}
		if request.State == modapi.ManualStateFailed || request.State == modapi.ManualStateUnknown {
			return nil
		}
		request.State = state
		request.Reason = reason
		request.UpdatedAt = s.now().UTC()
		record, err := s.get(ctx, okrStateCollection, okrManualKey(direction, tenure, requestID))
		if err != nil {
			return err
		}
		expected := revisionOf(record)
		op, err := okrPut(okrStateCollection, okrManualKey(direction, tenure, requestID), expected,
			okrManualSortKey(direction, tenure, requestID, request.UpdatedAt), request)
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

// boundAdmissionCommit names the admission record CAS revision and the
// finalized record appended to the ledger batch that commits the artifact
// receipt. Manual requests and merge events share this one atomic path.
type boundAdmissionCommit struct {
	key     string
	rev     modapi.RecordRevision
	sortKey []byte
	data    []byte
}

// commitManualAdmission encodes the terminal manual request for the ledger
// batch while retaining its CAS revision and ordering key.
func (s *okrStore) commitManualAdmission(request manualCollectionRequest, record *modapi.StorageRecord) (*boundAdmissionCommit, error) {
	committed := request
	committed.State = modapi.ManualStateCommitted
	committed.Reason = ""
	committed.UpdatedAt = s.now().UTC()
	data, err := okrEncode(committed)
	if err != nil {
		return nil, err
	}
	return &boundAdmissionCommit{
		key:     okrManualKey(request.DirectionID, request.TenureID, request.RequestID),
		rev:     revisionOf(record),
		sortKey: okrManualSortKey(request.DirectionID, request.TenureID, request.RequestID, committed.UpdatedAt),
		data:    data,
	}, nil
}

// DispatchArtifact validates the node-produced payload and commits it through
// the fenced ledger. For a manual occurrence the request reaches committed in
// the same atomic batch as the receipt and observations.
func (s *okrStore) DispatchArtifact(ctx context.Context, occurrence modapi.ScheduleOccurrence, payload json.RawMessage) error {
	if err := s.ready(); err != nil {
		return err
	}
	var in okrwire.ArtifactIngestRequest
	if err := json.Unmarshal(payload, &in); err != nil {
		return okrInvalidf("artifact payload is not valid JSON: %v", err)
	}
	record, err := s.get(ctx, okrStateCollection, occurrence.OwnerKey)
	if err != nil {
		return err
	}
	if record == nil {
		return modapi.ErrScheduleNotEligible
	}
	binding, err := okrDecode[collectionBinding](record)
	if err != nil {
		return err
	}
	ticket, cycleView, err := s.admitCollectionWithCycle(ctx, binding.Direction, binding.Tenure)
	if err != nil {
		return err
	}
	// The pre-run proof must still match at receipt time; the ledger batch
	// re-checks the binding, controls, pointer and cycle revisions as well.
	if err := s.verifyCollectionProof(ticket.binding, cycleView); err != nil {
		return err
	}

	// Only the execution admission can be committed with its artifact. The
	// receipt's idempotent replay is handled inside ingest; a terminal
	// admission is never reopened to bypass this state guard.
	var admission *boundAdmissionCommit
	if occurrence.RequestID != "" {
		requestID := string(occurrence.RequestID)
		request, loadErr := s.loadManualRequest(ctx, binding.Direction, binding.Tenure, requestID)
		if loadErr != nil {
			return loadErr
		}
		if request == nil || request.State != modapi.ManualStateExecution ||
			request.RunID != string(occurrence.RunID) {
			return modapi.ErrScheduleNotEligible
		}
		requestRecord, getErr := s.get(ctx, okrStateCollection, okrManualKey(binding.Direction, binding.Tenure, requestID))
		if getErr != nil {
			return getErr
		}
		if requestRecord == nil {
			return modapi.ErrScheduleNotEligible
		}
		admission, err = s.commitManualAdmission(*request, requestRecord)
		if err != nil {
			return err
		}
	} else if occurrence.EventKey != "" {
		eventAdmission, loadErr := s.loadMergeEvent(ctx, binding.Direction, binding.Tenure, occurrence.EventKey)
		if loadErr != nil {
			return loadErr
		}
		if eventAdmission != nil &&
			eventAdmission.State == modapi.ManualStateCommitted &&
			eventAdmission.RunID == string(occurrence.RunID) {
			if eventAdmission.CycleID != ticket.cycle {
				// The committed observation belongs to the original cycle; a
				// replay after rollover must not be ingested into the active one.
				return modapi.ErrScheduleNotEligible
			}
			// The receipt replay below is idempotent and writes no new evidence.
		} else {
			admission, err = s.commitMergeEvent(ctx, binding, occurrence, ticket)
			if err != nil {
				return err
			}
		}
	}

	occurrenceID := string(occurrence.RunID)
	if occurrenceID == "" {
		occurrenceID = okrIDHash(string(payload))
	}
	if _, err := s.ingestBoundArtifactWithAdmission(ctx, ticket, occurrenceID, in, admission); err != nil {
		return err
	}
	return nil
}
