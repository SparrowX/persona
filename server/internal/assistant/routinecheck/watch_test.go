package routinecheck

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestParkWatchPreflightDefersUnavailableExecution(t *testing.T) {
	w := db.ParkWatchCondition{Machine: "computer", Trigger: "match_regex", MatchRegex: "success"}
	for _, tc := range []struct {
		name   string
		result proto.RoutineCheckResult
		runErr error
		want   string
	}{
		{name: "transport", runErr: rpc.ErrClosed},
		{name: "timeout", runErr: context.DeadlineExceeded},
		{name: "node timeout", runErr: &rpc.Error{Message: context.DeadlineExceeded.Error()}},
		{name: "cancelled", runErr: context.Canceled},
		{name: "unavailable capability data", runErr: RequireWatchCapabilities(&w, onlyBaseWatch(false))},
		{name: "known old node", runErr: RequireWatchCapabilities(&w, onlyBaseWatch(true)), want: "upgrade the node for match_regex"},
		{name: "command exit", result: proto.RoutineCheckResult{OutputHash: strings.Repeat("a", 64), ExitCode: 1}, want: "exited nonzero"},
		{name: "node execution error", runErr: &rpc.Error{Message: "watch shell exited before command started"}, want: "shell exited"},
		{name: "invalid response", want: "invalid observation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := PreflightWatch(w, tc.result, tc.runErr)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("preflight must defer this error to polling: %v", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("preflight = %v, want an error containing %q", err, tc.want)
			}
		})
	}
}

type onlyBaseWatch bool

func (d onlyBaseWatch) NodeAnnounced(_, capability string) bool {
	return bool(d) && capability == nodeproto.ParkWatch
}

func TestParkWatchObservation(t *testing.T) {
	now := time.Now()
	result := proto.RoutineCheckResult{OutputHash: strings.Repeat("a", 64)}
	w := db.ParkWatchCondition{Trigger: "changed"}
	first := ObserveWatch(w, db.ParkWatchObservation{}, result, nil, now)
	if first.Hit || first.Baseline != result.OutputHash {
		t.Fatal("first result did not establish baseline")
	}
	same := ObserveWatch(w, first, result, nil, now)
	if same.Hit {
		t.Fatal("same output woke supervisor")
	}
	result.OutputHash = strings.Repeat("b", 64)
	changed := ObserveWatch(w, same, result, nil, now)
	if !changed.Hit {
		t.Fatal("changed output did not wake supervisor")
	}
	for _, err := range []error{context.DeadlineExceeded, context.Canceled} {
		failed := ObserveWatch(w, first, result, err, now)
		if failed.Hit || failed.Baseline != first.Baseline || failed.Failures != 1 {
			t.Fatal("failed command changed evidence")
		}
	}
	for _, code := range []int{-1, 2, 126, 127} {
		result.ExitCode = code
		failed := ObserveWatch(db.ParkWatchCondition{Trigger: "exit_code", ExitCode: code}, first, result, nil, now)
		if failed.Hit || failed.Failures != 1 {
			t.Fatal("script failure counted as hit")
		}
	}
	result.ExitCode = 0
	result.Matched = true
	if !ObserveWatch(db.ParkWatchCondition{Trigger: "match"}, first, result, nil, now).Hit {
		t.Fatal("match ignored")
	}
	result.ExitCode = 1
	if ObserveWatch(db.ParkWatchCondition{Trigger: "match"}, first, result, nil, now).Hit {
		t.Fatal("failed match command woke supervisor")
	}
	if !ObserveWatch(db.ParkWatchCondition{Trigger: "exit_code", ExitCode: 1}, first, result, nil, now).Hit {
		t.Fatal("absence predicate ignored")
	}
}

func TestParkWatchTypedFailureAndLegacyStorage(t *testing.T) {
	for _, raw := range []string{`{"error":"old failure","baseline":"keep","failures":2}`, `{"failure":{"code":"timeout","message":"new failure"},"error":"ignored","baseline":"keep","failures":2}`} {
		var o db.ParkWatchObservation
		if err := json.Unmarshal([]byte(raw), &o); err != nil {
			t.Fatal(err)
		}
		if o.Failure == nil || !o.Failure.Code.Valid() || o.Baseline != "keep" || o.Failures != 2 {
			t.Fatalf("migration lost state: %+v", o)
		}
		encoded, err := json.Marshal(o)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(encoded), `"error"`) {
			t.Fatal("legacy string escaped into new storage")
		}
		var again db.ParkWatchObservation
		if err := json.Unmarshal(encoded, &again); err != nil || again.Failure.Message != o.Failure.Message {
			t.Fatal("typed restart failed", err)
		}
	}
	for _, tc := range []struct {
		err  error
		code assistantwire.TodoWaitWatchFailureCode
	}{
		{context.DeadlineExceeded, assistantwire.TodoWaitWatchFailureCodeTimeout},
		{context.Canceled, assistantwire.TodoWaitWatchFailureCodeCancelled},
		{ErrWatchUnavailable, assistantwire.TodoWaitWatchFailureCodeUnavailable},
		{errInvalidWatchResult, assistantwire.TodoWaitWatchFailureCodeInvalidResult},
		{errors.New("runner failed"), assistantwire.TodoWaitWatchFailureCodeExecutionFailed},
	} {
		prev := db.ParkWatchObservation{Baseline: strings.Repeat("a", 64)}
		o := ObserveWatch(db.ParkWatchCondition{Trigger: "changed"}, prev, proto.RoutineCheckResult{}, tc.err, time.Now())
		if o.Failure == nil || o.Failure.Code != tc.code || o.Hit || o.Baseline != prev.Baseline {
			t.Fatalf("typed failure: %+v", o)
		}
		ok := ObserveWatch(db.ParkWatchCondition{Trigger: "changed"}, o, proto.RoutineCheckResult{OutputHash: prev.Baseline}, nil, time.Now())
		if ok.Failure != nil {
			t.Fatal("successful result retained stale failure")
		}
	}
}

func TestObserveWatchBrokenCommandAndEpisodeReset(t *testing.T) {
	now := time.Now()
	broken := proto.RoutineCheckResult{ExitCode: 1, OutputHash: strings.Repeat("c", 64),
		Reason: `Unknown JSON field: "closedByPullRequestsReferences"`, Summary: `Unknown JSON field: "closedByPullRequestsReferences"`}
	w := db.ParkWatchCondition{Trigger: "changed"}
	var prev db.ParkWatchObservation
	for i := 1; i <= 3; i++ {
		next := ObserveWatch(w, prev, broken, nil, now.Add(time.Duration(i)*time.Minute))
		if next.Hit || next.Failures != i || next.Failure == nil || !next.FailureTerminal {
			t.Fatalf("poll %d: %+v", i, next)
		}
		if i == 3 {
			next.FailureTold = true
		}
		prev = next
	}
	repaired := ObserveWatch(w, prev, proto.RoutineCheckResult{ExitCode: 0, OutputHash: strings.Repeat("d", 64)}, nil, now.Add(4*time.Minute))
	if repaired.Failures != 0 || repaired.FailureTold || repaired.Failure != nil || repaired.FailureTerminal {
		t.Fatalf("success must reset the episode: %+v", repaired)
	}
	// A plain exit 1 with no parser marker is still a failure for changed/match (nonzero exit).
	plain := ObserveWatch(db.ParkWatchCondition{Trigger: "match"}, db.ParkWatchObservation{},
		proto.RoutineCheckResult{ExitCode: 1, OutputHash: strings.Repeat("e", 64)}, nil, now)
	if plain.Failure == nil || plain.FailureTerminal || plain.Hit {
		t.Fatalf("plain match exit 1: %+v", plain)
	}
	// exit_code keeps 0/1 legal even without a parse diagnostic.
	predicate := ObserveWatch(db.ParkWatchCondition{Trigger: "exit_code", ExitCode: 1}, db.ParkWatchObservation{},
		proto.RoutineCheckResult{ExitCode: 1, OutputHash: strings.Repeat("f", 64)}, nil, now)
	if predicate.Failure != nil || !predicate.Hit {
		t.Fatalf("exit_code=1 predicate: %+v", predicate)
	}
	// Preflight rejects a parser-broken command but admits a plain exit_code=1 predicate.
	if err := PreflightWatch(w, broken, nil); err == nil {
		t.Fatal("broken command passed preflight")
	}
	if err := PreflightWatch(db.ParkWatchCondition{Trigger: "exit_code", ExitCode: 1},
		proto.RoutineCheckResult{ExitCode: 1, OutputHash: strings.Repeat("f", 64)}, nil); err != nil {
		t.Fatalf("plain exit_code preflight: %v", err)
	}
}

func TestDecideEpisodeTerminalAndAlertOnce(t *testing.T) {
	broken := db.ParkWatchObservation{Failures: 3, FailureTerminal: true, Result: proto.RoutineCheckResult{OutputHash: strings.Repeat("c", 64)}}
	d := DecideEpisode(broken, db.ParkWatchObservation{Failures: 2}, false)
	if !d.Alert() || !d.TerminalStop() || d.WakeKey() != "failures" {
		t.Fatalf("terminal episode decision: %+v", d)
	}
	// The alert is one-shot: once FailureTold is set, a later poll keeps the row stopped but does not re-alert.
	told := broken
	told.FailureTold = true
	d2 := DecideEpisode(told, told, false)
	if d2.Alert() || !d2.TerminalStop() {
		t.Fatalf("second episode decision: %+v", d2)
	}
	// Transient failures keep polling and alert at three but do not stop the row.
	transient := db.ParkWatchObservation{Failures: 3}
	d3 := DecideEpisode(transient, db.ParkWatchObservation{Failures: 2}, false)
	if !d3.Alert() || d3.TerminalStop() || d3.FailedWait() {
		t.Fatalf("transient decision: %+v", d3)
	}
	// AgentWait failure ends the wait and suppresses the generic wake key.
	d4 := DecideEpisode(broken, db.ParkWatchObservation{Failures: 2}, true)
	if !d4.FailedWait() || d4.WakeKey() != "" || d4.TerminalStop() {
		t.Fatalf("agent wait decision: %+v", d4)
	}
	// A hit takes the hit key and is not an alert.
	hit := db.ParkWatchObservation{Hit: true, Result: proto.RoutineCheckResult{OutputHash: "abc"}}
	d5 := DecideEpisode(hit, db.ParkWatchObservation{}, false)
	if d5.Alert() || d5.WakeKey() != "hit@abc" {
		t.Fatalf("hit decision: %+v", d5)
	}
	detail := FailureAlertDetail(broken, 3, 600)
	if !strings.Contains(detail, "failed 3 consecutive") {
		t.Fatalf("alert detail: %q", detail)
	}
	if FailureAlertDetail(db.ParkWatchObservation{Failures: 2}, 3, 600) != "" {
		t.Fatal("premature detail rendered")
	}
}

func TestParkWatchAdmission(t *testing.T) {
	input := db.ParkWatchCondition{Machine: "computer", Command: "gh run list", Trigger: "changed"}
	if err := ValidateWatch(&input); err != nil || input.Interval != 300 || input.Timeout != 30 {
		t.Fatalf("admission: %+v %v", input, err)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*db.ParkWatchCondition)
	}{
		{"short interval", func(w *db.ParkWatchCondition) { w.Interval = 59 }},
		{"long timeout", func(w *db.ParkWatchCondition) { w.Timeout = 121 }},
		{"missing match", func(w *db.ParkWatchCondition) { w.Trigger = "match" }},
		{"regex match", func(w *db.ParkWatchCondition) { w.Trigger, w.Match = "match", "succeed|failed|abort" }},
		{"forbidden", func(w *db.ParkWatchCondition) { w.Command = "rm file" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := input
			tc.mutate(&w)
			if ValidateWatch(&w) == nil {
				t.Fatal("invalid watch accepted")
			}
		})
	}
}
