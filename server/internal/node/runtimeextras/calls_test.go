package runtimeextras

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestAgyCompanionModeHelpersFallbackAware(t *testing.T) {
	for _, tc := range []struct {
		name      string
		rowMode   string
		savedMode string
		wantShown string
		wantSend  string
	}{
		{"live auto-to-bypass fallback omits send mode", proto.ModeBypass, "auto", proto.ModeBypass, ""},
		{"normal auto with auto row replays auto", "auto", "auto", "auto", "auto"},
		{"normal auto survives empty row after restart", "", "auto", "auto", "auto"},
		{"normal auto survives default row after restart", proto.ModeDefault, "auto", "auto", "auto"},
		{"normal auto survives acceptEdits row after restart", "acceptEdits", "auto", "auto", "auto"},
		{"normal auto survives plan row after restart", "plan", "auto", "auto", "auto"},
		{"saved bypassPermissions always replays", "", proto.ModeBypass, proto.ModeBypass, proto.ModeBypass},
		{"saved bypassPermissions with bypass row replays", proto.ModeBypass, proto.ModeBypass, proto.ModeBypass, proto.ModeBypass},
		{"saved acceptEdits never escalated by bypass row", proto.ModeBypass, "acceptEdits", "acceptEdits", "acceptEdits"},
		{"saved plan never escalated by bypass row", proto.ModeBypass, "plan", "plan", "plan"},
		{"saved default never escalated by bypass row", proto.ModeBypass, proto.ModeDefault, proto.ModeDefault, proto.ModeDefault},
		{"unset saved mode omits send mode", proto.ModeBypass, "", proto.ModeBypass, ""},
		{"unset saved mode with empty row", "", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := AgyShownMode(tc.rowMode, tc.savedMode); got != tc.wantShown {
				t.Errorf("AgyShownMode(%q, %q) = %q, want %q", tc.rowMode, tc.savedMode, got, tc.wantShown)
			}
			if got := AgySendMode(tc.rowMode, tc.savedMode); got != tc.wantSend {
				t.Errorf("AgySendMode(%q, %q) = %q, want %q", tc.rowMode, tc.savedMode, got, tc.wantSend)
			}
		})
	}
}

func TestStartRefused(t *testing.T) {
	for err, want := range map[error]bool{
		rpc.ErrNotSent: true, &rpc.Error{Code: "invalid_params"}: true, context.DeadlineExceeded: false, nil: false, rpc.ErrClosed: false,
		&rpc.Error{Code: proto.CodeStartOutcomeUnknown}: false, &rpc.Error{Code: "x", Data: []byte(`{"delivered":"unknown"}`)}: false,
	} {
		if got := StartRefused(err); got != want {
			t.Errorf("%v: %v", err, got)
		}
	}
}

func TestSendSeenChecksTurn(t *testing.T) {
	row := proto.Session{SourceKind: proto.SourceRuntime, Status: proto.StatusDone, Hierarchy: &proto.SessionHierarchy{RuntimeReadTurn: "current"}}
	lookup := func(id string) (proto.Session, bool) { return row, id == "chat" }
	var sent []proto.RuntimeSeen
	send := func(method string, params any) (json.RawMessage, error) {
		if method != "session.seen" {
			t.Fatal(method)
		}
		sent = append(sent, params.(proto.RuntimeSeen))
		return nil, nil
	}
	for _, receipt := range []proto.RuntimeSeen{
		{SessionID: "gone", Turn: "current"}, {SessionID: "chat", Turn: "previous"},
		{SessionID: "chat", Turn: "current"}, {SessionID: "legacy"},
	} {
		if err := SendSeen(receipt, lookup, send); err != nil {
			t.Fatal(err)
		}
	}
	if len(sent) != 2 || sent[0].Turn != "current" || sent[0].SessionID != "chat" || sent[1].SessionID != "legacy" || sent[1].Turn != "" {
		t.Fatalf("sent %+v", sent)
	}
}
