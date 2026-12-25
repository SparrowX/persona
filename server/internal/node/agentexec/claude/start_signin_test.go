package claude

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestStartSignInRefusalFailsOpenOnUncertainOrHealthyProbe(t *testing.T) {
	unknown := func(reason string) proto.ClaudeAuthStatus {
		return proto.ClaudeAuthStatus{State: proto.ClaudeAuthUnknown, Reason: reason, Version: "2.1.308"}
	}
	cases := []struct {
		name string
		st   proto.ClaudeAuthStatus
		err  error
	}{
		{"signed in", proto.ClaudeAuthStatus{State: proto.ClaudeLoggedIn, AuthMethod: "api_key_helper", Version: "2.1.308"}, nil},
		{"unreadable output", unknown(proto.ClaudeAuthUnreadable), nil},
		{"old cli", proto.ClaudeAuthStatus{State: proto.ClaudeAuthUnknown, Reason: proto.ClaudeAuthOld, Version: "2.1.30"}, nil},
		{"probe timeout", unknown(proto.ClaudeAuthTimeout), nil},
		{"not claude", unknown(proto.ClaudeAuthNotClaude), nil},
		{"unknown state", proto.ClaudeAuthStatus{State: proto.ClaudeAuthUnknown}, nil},
		{"probe error", proto.ClaudeAuthStatus{State: proto.ClaudeNotLoggedIn}, errors.New("probe failed")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			msg, launchers, refused := StartSignInRefusal(tc.st, tc.err, "claude", true, func() []string {
				called = true
				return []string{"claude-work"}
			})
			if refused || msg != "" || launchers != nil || called {
				t.Fatalf("got refused=%v msg=%q launchers=%v called=%v, want fail-open", refused, msg, launchers, called)
			}
		})
	}
}

func TestStartSignInRefusalPlainAndGuessedLauncher(t *testing.T) {
	signedOut := proto.ClaudeAuthStatus{State: proto.ClaudeNotLoggedIn, AuthMethod: "none", APIProvider: "firstParty"}

	called := false
	msg, launchers, refused := StartSignInRefusal(signedOut, nil, "claude-work", false, func() []string {
		called = true
		return []string{"claude-gw"}
	})
	if !refused || called || launchers != nil {
		t.Fatalf("plain launcher: refused=%v called=%v launchers=%v", refused, called, launchers)
	}
	if !strings.Contains(msg, `launcher "claude-work"`) || !strings.Contains(msg, "claude auth login") {
		t.Fatalf("plain launcher message = %q", msg)
	}

	msg, launchers, refused = StartSignInRefusal(signedOut, nil, "claude", true, func() []string {
		return []string{"claude-gw", "claude-work"}
	})
	if !refused || !slices.Equal(launchers, []string{"claude-gw", "claude-work"}) {
		t.Fatalf("guessed launcher: refused=%v launchers=%v", refused, launchers)
	}
	for _, anchor := range []string{"no record of the launcher", "tried plain `claude`", "Nothing was started", "launchers here: claude-gw, claude-work", "claude auth login"} {
		if !strings.Contains(msg, anchor) {
			t.Errorf("guessed launcher message %q missing %q", msg, anchor)
		}
	}

	msgNoOthers, launchersNoOthers, refusedNoOthers := StartSignInRefusal(signedOut, nil, "claude", true, func() []string { return nil })
	if !refusedNoOthers || len(launchersNoOthers) != 0 || !strings.Contains(msgNoOthers, "this computer lists no other Claude Code launchers") {
		t.Fatalf("guessed with no other launchers: refused=%v launchers=%v msg=%q", refusedNoOthers, launchersNoOthers, msgNoOthers)
	}
}
