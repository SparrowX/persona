package fleetcountadapt

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/agentviewwire"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func viewFor(t interface{ Fatalf(string, ...any) }, s proto.Session) *agentviewwire.AgentView {
	list := []proto.Session{s}
	AttachViews(list, func(*proto.Session) bool { return false }, nil)
	if list[0].View() == nil {
		t.Fatalf("session %s got no view", s.SessionID)
	}
	return list[0].View()
}

func TestUnconfirmedForegroundWithLiveShellIsBackgroundNotModel(t *testing.T) {
	for _, tc := range []struct {
		name  string
		shape func(*proto.Session)
	}{
		{"running shell", func(s *proto.Session) { s.Status = proto.StatusDone; s.State = proto.StateIdle }},
		{"background waiting", func(s *proto.Session) {
			s.Status = proto.StatusDone
			s.State = proto.StateIdle
			s.BackgroundWaiting = true
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := proto.Session{MachineID: "m", SessionID: "s", Status: proto.StatusDone, State: proto.StateIdle,
				TurnError: "Result unconfirmed. Check the conversation before retrying.", TurnErrorKind: proto.TurnErrorUser,
				TurnErrorCode: proto.TurnErrorForegroundUnconfirmed, BackgroundWorking: true,
				Background: []proto.BackgroundTask{{ID: "c/task-1", Kind: proto.BackgroundTaskKindShell}}}
			tc.shape(&s)
			v := viewFor(t, s)
			if v.Phase != agentviewwire.AgentPhaseWorking || v.Reason == nil || v.Reason.Kind != agentviewwire.AgentReasonBackground {
				t.Fatalf("view = %+v reason=%+v, want working/background", v, v.Reason)
			}
			if v.Reason.Kind == agentviewwire.AgentReasonModel {
				t.Fatal("live background lock wait must not surface as a model failure")
			}
		})
	}
}

func TestUnconfirmedForegroundWithoutBackgroundIsNotModel(t *testing.T) {
	stalledAt := proto.UnixTime32Of(time.Unix(1760000000, 0))
	cases := []proto.Session{
		{MachineID: "m", SessionID: "s", Status: proto.StatusDone, State: proto.StateIdle,
			TurnError: "Result unconfirmed. Check the conversation before retrying.", TurnErrorKind: proto.TurnErrorUser,
			TurnErrorCode: proto.TurnErrorForegroundUnconfirmed},
	}
	// context_stalled stays a real failure: repeated timeouts still report as an error.
	repeat := proto.Session{MachineID: "m", SessionID: "s", Status: proto.StatusDone, State: proto.StateIdle,
		TurnError: "Result unconfirmed. Check the conversation before retrying.", TurnErrorKind: proto.TurnErrorUser,
		TurnErrorCode: proto.TurnErrorContextStalled, BackgroundWorking: true,
		Background: []proto.BackgroundTask{{ID: "c/task-1", Kind: proto.BackgroundTaskKindShell}}}
	if v := viewFor(t, repeat); v.Phase != agentviewwire.AgentPhaseError || v.Reason == nil || v.Reason.Kind != agentviewwire.AgentReasonModel {
		t.Fatalf("context_stalled with background = %+v reason=%+v, want error/model", v, v.Reason)
	}
	for i, s := range cases {
		v := viewFor(t, s)
		if v.Reason == nil || v.Reason.Kind != agentviewwire.AgentReasonSeen {
			t.Fatalf("case %d: view = %+v reason=%+v, want idle/seen without a model failure", i, v, v.Reason)
		}
	}
	// A stalled shell has no live background working state: the turn stays settled and no model error is shown.
	stalled := proto.Session{MachineID: "m", SessionID: "s", Status: proto.StatusDone, State: proto.StateIdle,
		TurnError: "Result unconfirmed. Check the conversation before retrying.", TurnErrorKind: proto.TurnErrorUser,
		TurnErrorCode: proto.TurnErrorForegroundUnconfirmed, BackgroundStalledSince: stalledAt,
		Background: []proto.BackgroundTask{{ID: "c/task-1", Kind: proto.BackgroundTaskKindShell}}}
	if v := viewFor(t, stalled); v.Reason == nil || v.Reason.Kind != agentviewwire.AgentReasonSeen {
		t.Fatalf("stalled shell view = %+v reason=%+v, want idle/seen without a model failure", v, v.Reason)
	}
}

func TestRealModelFailureStillReportsModel(t *testing.T) {
	for _, s := range []proto.Session{
		{MachineID: "m", SessionID: "s", Status: proto.StatusDone, State: proto.StateIdle,
			TurnError: "API Error: 503 Service Unavailable", TurnErrorCode: proto.TurnErrorUpstreamUnavailable},
		{MachineID: "m", SessionID: "s", Status: proto.StatusDone, State: proto.StateIdle,
			TurnError: "API Error: 401 invalid x-api-key", TurnErrorKind: proto.TurnErrorUser, TurnErrorCode: proto.TurnErrorAuthFailed},
		{MachineID: "m", SessionID: "s", Status: proto.StatusWorking, State: proto.StateIdle,
			TurnError: "Result unconfirmed. Check the conversation before retrying.", TurnErrorKind: proto.TurnErrorUser,
			TurnErrorCode: proto.TurnErrorContextStalled},
	} {
		v := viewFor(t, s)
		if v.Phase != agentviewwire.AgentPhaseError || v.Reason == nil || v.Reason.Kind != agentviewwire.AgentReasonModel {
			t.Fatalf("view = %+v reason=%+v, want error/model", v, v.Reason)
		}
	}
}

func TestForegroundUnconfirmedNeverShowsModelFailureAsProperty(t *testing.T) {
	kinds := []string{"", proto.TurnErrorUser, proto.TurnErrorTransient, proto.TurnErrorUsageLimit, proto.TurnErrorStopped}
	states := []string{proto.StateIdle, proto.StateUnread, proto.StateUnknown}
	statuses := []string{proto.StatusDone, proto.StatusIdle, proto.StatusWorking}
	rapid.Check(t, func(rt *rapid.T) {
		s := proto.Session{MachineID: "m", SessionID: "s",
			State: rapid.SampledFrom(states).Draw(rt, "state"), Status: rapid.SampledFrom(statuses).Draw(rt, "status"),
			TurnError:     "Result unconfirmed. Check the conversation before retrying.",
			TurnErrorKind: rapid.SampledFrom(kinds).Draw(rt, "kind"), TurnErrorCode: proto.TurnErrorForegroundUnconfirmed,
			BackgroundWorking: rapid.Bool().Draw(rt, "bgWorking"),
			Background:        []proto.BackgroundTask{{ID: "c/task-1", Kind: proto.BackgroundTaskKindShell}}}
		if rapid.Bool().Draw(rt, "stalled") {
			s.BackgroundStalledSince = proto.UnixTime32Of(time.Unix(1760000000, 0))
		}
		if rapid.Bool().Draw(rt, "subagent") {
			s.Subagents = []proto.Subagent{{Running: true}}
		}
		v := viewFor(rt, s)
		if v.Phase == agentviewwire.AgentPhaseError && v.Reason != nil && v.Reason.Kind == agentviewwire.AgentReasonModel {
			rt.Fatalf("foreground_unconfirmed surfaced as error/model: %+v %+v", s, v)
		}
	})
}
