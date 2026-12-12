package routinecheck

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/parkwatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

var errInvalidWatchResult = parkwatch.ErrInvalidResult

// ErrWatchUnavailable reports that the computer cannot run this observation.
var ErrWatchUnavailable = parkwatch.ErrUnavailable

// errWatchUpgradeRequired identifies a node that advertised watch support but lacks a required capability.
var errWatchUpgradeRequired = fmt.Errorf("%w: upgrade the node", ErrWatchUnavailable)

// RequireWatchCapabilities checks the features needed by the condition before calling the node.
func RequireWatchCapabilities(w *db.ParkWatchCondition, devices any) error {
	nodes, announced := devices.(interface {
		NodeAnnounced(id, capability string) bool
	})
	if !announced || !nodes.NodeAnnounced(w.Machine, nodeproto.ParkWatch) {
		return ErrWatchUnavailable
	}
	if (w.Trigger == "match_any" || w.Trigger == "match_regex") && !nodes.NodeAnnounced(w.Machine, nodeproto.ParkWatchPatterns) {
		return fmt.Errorf("%w for %s", errWatchUpgradeRequired, w.Trigger)
	}
	if strings.Contains(w.Command, ">") && !nodes.NodeAnnounced(w.Machine, nodeproto.ParkWatchSinkRedirects) {
		return fmt.Errorf("%w for watch output redirection", errWatchUpgradeRequired)
	}
	return nil
}

// RunWatch sends one bounded observation request to the selected node.
func RunWatch(ctx context.Context, w *db.ParkWatchCondition, call func(context.Context, string, string, any, any) error) (proto.RoutineCheckResult, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(w.Timeout+3)*time.Second)
	defer cancel()
	var result proto.RoutineCheckResult
	err := call(ctx, w.Machine, proto.MethodWatchCheck, proto.RoutineCheckParams{Command: w.Command, Timeout: w.Timeout, Match: w.Match, MatchAny: w.MatchAny, MatchRegex: w.MatchRegex}, &result)
	return result, err
}

const (
	WatchScopeReviewer = "reviewer"
	WatchScopeOwner    = "owner"
)

// WatchReviewerAllowed recognizes a current internal approval of a read-only query.
func WatchReviewerAllowed(p assistantwire.WatchPermission, ix proto.Interaction, r proto.Resolution) bool {
	return r.AnsweredBy == proto.AnsweredByAssistant && r.Allow != nil && *r.Allow && !r.Late && !r.Dismiss && !r.Cancel &&
		!ix.DecisionClass.Valid() && p.Scope == WatchScopeReviewer && p.Reviewer != "" &&
		p.Requester == ix.SessionID && p.Reviewer != p.Requester
}

// ValidateWatch checks the condition and fills in default timing.
func ValidateWatch(w *db.ParkWatchCondition) error {
	if w == nil {
		return errors.New("evidence.watch is required")
	}
	risk, interval, timeout, err := parkwatch.ValidateNewMatch(w.Machine, w.Command, w.Trigger, w.Match, w.MatchAny, w.MatchRegex, w.ExitCode, w.Interval, w.Timeout)
	w.Risk, w.Interval, w.Timeout = risk, interval, timeout
	return err
}

// ValidateStoredWatch preserves the literal match semantics of existing watches.
func ValidateStoredWatch(w *db.ParkWatchCondition) error {
	risk, interval, timeout, err := parkwatch.Validate(w.Machine, w.Command, w.Trigger, w.Match, w.MatchAny, w.MatchRegex, w.ExitCode, w.Interval, w.Timeout)
	w.Risk, w.Interval, w.Timeout = risk, interval, timeout
	return err
}

// ObserveWatch evaluates one poll. Exit code 1 is a legal predicate for exit_code triggers; match and changed
// require a zero exit, and a nonzero exit there is an execution failure rather than a non-match/unchanged value.
// Parser diagnostics fail every trigger because they describe the command rather than the observed object.
// Terminal failures (parse/usage/invalid result) are marked so the caller can stop polling a broken command;
// transport failures stay retryable. A successful observation resets the streak and FailureTold so a repaired command
// can alert on a later episode. The first changed result establishes the baseline.
func ObserveWatch(w db.ParkWatchCondition, prev db.ParkWatchObservation, result proto.RoutineCheckResult, runErr error, now time.Time) db.ParkWatchObservation {
	v := parkwatch.Observe(w.Trigger, w.ExitCode, prev.Baseline, result, runErr)
	next := prev
	next.CheckedAt, next.Result, next.Hit = now, result, v.Hit()
	next.FailureTerminal = v.Terminal()
	if v.FailureCode() != "" {
		next.Failure = &assistantwire.TodoWaitWatchFailure{Code: v.FailureCode(), Message: v.FailureMessage()}
		next.Failures++
		return next
	}
	next.Failure, next.Failures, next.FailureTold = nil, 0, false
	if v.Baseline() != "" {
		next.Baseline = v.Baseline()
	}
	return next
}

// Preflight validates one admission execution without evaluating its trigger. An exit_code watch may already observe
// its expected 0 or 1; match and changed must exit 0. Parse errors and invalid result shapes always reject
// admission. Polling handles temporary failures when no command result is available.
func PreflightWatch(w db.ParkWatchCondition, result proto.RoutineCheckResult, runErr error) error {
	if runErr != nil && !errors.Is(runErr, errWatchUpgradeRequired) && !errors.Is(runErr, errInvalidWatchResult) {
		var remoteErr *rpc.Error
		if !errors.As(runErr, &remoteErr) || errors.Is(runErr, context.DeadlineExceeded) || errors.Is(runErr, context.Canceled) ||
			remoteErr.Message == context.DeadlineExceeded.Error() || remoteErr.Message == context.Canceled.Error() {
			return nil
		}
	}
	return parkwatch.Preflight(w.Trigger, result, runErr)
}

// EpisodeDecision is the caller's row/park action after one observation; DecideEpisode makes one.
type EpisodeDecision struct {
	alert        bool
	terminalStop bool
	failedWait   bool
	wakeKey      string
}

// Alert reports whether the observation raises the one failure alert of its episode.
func (d EpisodeDecision) Alert() bool { return d.alert }

// TerminalStop reports whether a terminal failure stops the watch.
func (d EpisodeDecision) TerminalStop() bool { return d.terminalStop }

// FailedWait reports whether an open AgentWait fails after the third failure.
func (d EpisodeDecision) FailedWait() bool { return d.failedWait }

// WakeKey is the row's wake key, or "" when the observation wakes nobody.
func (d EpisodeDecision) WakeKey() string { return d.wakeKey }

// DecideEpisode maps an observation and the previous ledger to the poll row action. agentWait marks an AgentWait
// whose outcome is still open; the fixed threshold is shared with the three-failure alert.
func DecideEpisode(o, prev db.ParkWatchObservation, agentWait bool) EpisodeDecision {
	d := EpisodeDecision{failedWait: agentWait && o.Failures >= 3}
	if o.Hit {
		d.wakeKey = "hit@" + o.Result.OutputHash
	}
	if o.Failures >= 3 && !prev.FailureTold {
		d.alert = true
		if d.wakeKey == "" {
			d.wakeKey = "failures"
		}
	}
	if d.failedWait {
		d.wakeKey = ""
	} else if o.Failures >= 3 && o.FailureTerminal {
		d.terminalStop = true
	}
	return d
}

// FailureAlertDetail renders the one supervisor signal detail for a failed episode.
func FailureAlertDetail(o db.ParkWatchObservation, threshold int, limit int) string {
	if o.Hit || o.Failures < threshold {
		return ""
	}
	return textfmt.Clip(fmt.Sprintf(
		"Watch command failed %d consecutive times and cannot satisfy the wait; the command may be broken. Last diagnostic: %s",
		o.Failures, o.FailureMessage()), limit)
}
