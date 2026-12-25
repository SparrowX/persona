package agyprofiletest_test

import (
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestAgyNativeMigrateNodeRouting(t *testing.T) {
	hub, sock, cleanup := startResidentAgyPeer(t, nil)
	defer cleanup()

	fr := dialFakeAgy(t, sock, map[string]any{"modes": true, "model": true})
	work := t.TempDir()
	sid := "agy-11111111-2222-3333-4444-555555555501"
	asstSID := "agy-11111111-2222-3333-4444-555555555502"
	managedSID := "agy-11111111-2222-3333-4444-555555555503"

	var sessionsMu sync.Mutex
	sessions := []proto.Session{
		{
			SessionID: sid, Cwd: work, Status: proto.StatusIdle, Launcher: "agy",
			AgentLabel: "Antigravity", StartedByPersona: true,
		},
	}
	fr.answer = func(method string, params json.RawMessage) (any, error) {
		if method == "session.start" {
			var p map[string]any
			_ = json.Unmarshal(params, &p)
			var sess proto.Session
			if p["assistant"] == true {
				sess = proto.Session{
					SessionID: asstSID, Cwd: work, Status: proto.StatusIdle, Launcher: "agy",
					AgentLabel: "Antigravity", Assistant: true, StartedByPersona: true,
				}
			} else {
				sess = proto.Session{
					SessionID: managedSID, Cwd: work, Status: proto.StatusIdle, Launcher: "corp-agy",
					AgentLabel: "Antigravity", StartedByPersona: true,
				}
			}
			sessionsMu.Lock()
			sessions = append(sessions, sess)
			list := append([]proto.Session(nil), sessions...)
			sessionsMu.Unlock()
			_ = fr.peer.Notify("runtime.sessions", map[string]any{"sessions": list})
			return map[string]any{"session": sess}, nil
		}
		return map[string]any{"ok": true}, nil
	}
	if err := fr.peer.Notify("runtime.sessions", map[string]any{"sessions": sessions}); err != nil {
		t.Fatal(err)
	}
	waitSession := func(t *testing.T, wantID string) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		tick := time.NewTicker(15 * time.Millisecond)
		defer tick.Stop()
		for {
			raw, err := hubCallRaw(t, hub, "sessions.list", map[string]any{})
			if err == nil && json.Valid(raw) {
				var listed struct{ Sessions []proto.Session }
				if json.Unmarshal(raw, &listed) == nil {
					for _, s := range listed.Sessions {
						if s.SessionID == wantID {
							return
						}
					}
				}
			}
			if !time.Now().Before(deadline) {
				t.Fatalf("timed out waiting for fake Antigravity session %s", wantID)
			}
			<-tick.C
		}
	}
	waitSession(t, sid)

	t.Run("session.send forwards explicit native migrate channel", func(t *testing.T) {
		before := len(fr.got("session.send"))
		if _, err := hubCallRaw(t, hub, "session.send", map[string]any{
			"session_id":        sid,
			"text":              "Continue on API key",
			"migrate_auth_mode": proto.AgyAuthModeGeminiAPIKey,
		}); err != nil {
			t.Fatalf("session.send with migrate_auth_mode: %v", err)
		}
		got := fr.got("session.send")
		if len(got) != before+1 {
			t.Fatalf("companion session.send count = %d, want %d", len(got), before+1)
		}
		var sent struct {
			Channel struct {
				ID       string            `json:"id"`
				AuthMode string            `json:"auth_mode"`
				Rev      string            `json:"rev"`
				Migrate  bool              `json:"migrate"`
				Env      map[string]string `json:"env"`
			} `json:"channel"`
			NativeChannel bool `json:"native_channel"`
		}
		if err := json.Unmarshal(got[len(got)-1], &sent); err != nil {
			t.Fatal(err)
		}
		if sent.Channel.ID != "native" || sent.Channel.AuthMode != proto.AgyAuthModeGeminiAPIKey || !sent.Channel.Migrate || sent.Channel.Rev != "" || len(sent.Channel.Env) != 0 || sent.NativeChannel {
			t.Fatalf("forwarded session.send channel = %+v", sent)
		}
	})

	t.Run("session.send fails closed on invalid mode and managed launcher sessions", func(t *testing.T) {
		if _, err := hubCallRaw(t, hub, "launchers.managed", map[string]any{
			"launchers": []proto.ManagedLauncher{{
				Name:    "corp-agy",
				Agent:   "agy",
				BaseURL: "https://gw.example.com",
				APIKey:  "sk-managed",
				Rev:     "r1",
			}},
		}); err != nil {
			t.Fatalf("launchers.managed: %v", err)
		}
		if _, err := hubCallRaw(t, hub, "session.start", map[string]any{
			"cwd":      work,
			"launcher": "corp-agy",
			"host":     proto.HostAgy,
		}); err != nil {
			t.Fatalf("session.start managed: %v", err)
		}
		waitSession(t, managedSID)

		before := len(fr.got("session.send"))
		_, err := hubCallRaw(t, hub, "session.send", map[string]any{
			"session_id":        sid,
			"text":              "Invalid mode",
			"migrate_auth_mode": "bogus",
		})
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != "bad_request" || !sessionexec.ConfirmedNotDelivered(err) {
			t.Fatalf("invalid migrate_auth_mode = %+v, want undelivered bad_request", err)
		}

		_, err = hubCallRaw(t, hub, "session.send", map[string]any{
			"session_id":        managedSID,
			"text":              "Managed launcher cannot migrate",
			"migrate_auth_mode": proto.AgyAuthModeGeminiAPIKey,
		})
		if !errors.As(err, &re) || re.Code != proto.CodeAgyChannelMismatch || !sessionexec.ConfirmedNotDelivered(err) {
			t.Fatalf("managed launcher migrate = %+v, want undelivered channel_mismatch", err)
		}
		if len(fr.got("session.send")) != before {
			t.Fatalf("refused migrate calls reached companion: got %d, want %d", len(fr.got("session.send")), before)
		}
	})

	t.Run("assistant.send forwards migrate channel, blocks managed launcher, and normalizes bare legacy refusal", func(t *testing.T) {
		// Start an Antigravity assistant session so node state tracks it as a runtime assistant.
		if _, err := hubCallRaw(t, hub, "assistant.send", map[string]any{
			"cwd":      work,
			"launcher": "agy",
			"runtime":  "agy",
			"text":     "Initial assistant turn",
		}); err != nil {
			t.Fatalf("initial assistant.send: %v", err)
		}
		waitSession(t, asstSID)

		before := len(fr.got("session.send"))
		if _, err := hubCallRaw(t, hub, "assistant.send", map[string]any{
			"session_id":        asstSID,
			"cwd":               work,
			"launcher":          "agy",
			"runtime":           "agy",
			"text":              "Continue assistant on OAuth",
			"migrate_auth_mode": proto.AgyAuthModeOAuth,
		}); err != nil {
			t.Fatalf("assistant.send with migrate_auth_mode: %v", err)
		}
		got := fr.got("session.send")
		if len(got) != before+1 {
			t.Fatalf("companion assistant session.send count = %d, want %d", len(got), before+1)
		}
		var sent struct {
			Channel struct {
				ID       string `json:"id"`
				AuthMode string `json:"auth_mode"`
				Migrate  bool   `json:"migrate"`
			} `json:"channel"`
		}
		if err := json.Unmarshal(got[len(got)-1], &sent); err != nil {
			t.Fatal(err)
		}
		if sent.Channel.ID != "native" || sent.Channel.AuthMode != proto.AgyAuthModeOAuth || !sent.Channel.Migrate {
			t.Fatalf("forwarded assistant channel = %+v", sent)
		}

		beforeBlocked := len(fr.got("session.send"))
		_, err := hubCallRaw(t, hub, "assistant.send", map[string]any{
			"session_id":        asstSID,
			"cwd":               work,
			"launcher":          "corp-agy",
			"runtime":           "agy",
			"text":              "Managed assistant launcher cannot migrate",
			"migrate_auth_mode": proto.AgyAuthModeGeminiAPIKey,
		})
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != proto.CodeAgyChannelMismatch || !sessionexec.ConfirmedNotDelivered(err) {
			t.Fatalf("managed assistant migrate = %+v, want undelivered channel_mismatch", err)
		}
		if len(fr.got("session.send")) != beforeBlocked {
			t.Fatalf("managed assistant migrate reached companion")
		}

		fr.mu.Lock()
		fr.answer = func(method string, params json.RawMessage) (any, error) {
			if method == "session.send" {
				return nil, &rpc.Error{Code: proto.CodeAgyChannelRequired, Message: "bare legacy refusal"}
			}
			return map[string]any{"ok": true}, nil
		}
		fr.mu.Unlock()

		_, err = hubCallRaw(t, hub, "assistant.send", map[string]any{
			"session_id": asstSID,
			"cwd":        work,
			"launcher":   "agy",
			"runtime":    "agy",
			"text":       "Trigger bare refusal",
		})
		if !errors.As(err, &re) || re.Code != proto.CodeAgyChannelRequired || !sessionexec.ConfirmedNotDelivered(err) {
			t.Fatalf("bare legacy channel_required = %+v, want confirmed non-delivery", err)
		}
	})
}
