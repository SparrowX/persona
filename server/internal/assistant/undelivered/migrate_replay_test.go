package undelivered

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

type migrateReplayHost struct {
	*fakeHost
	recMu      sync.Mutex
	msgParams  []map[string]any
	deviceSent []map[string]any
}

func newMigrateReplayBook(t *testing.T) (*Component, *migrateReplayHost) {
	t.Helper()
	mu := new(sync.Mutex)
	h := &migrateReplayHost{
		fakeHost: &fakeHost{FakeBase: platformtest.NewBase(t), mu: mu},
	}
	h.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
		if method == assistantwire.DeviceSessionSend {
			h.recMu.Lock()
			h.deviceSent = append(h.deviceSent, maps.Clone(params.(map[string]any)))
			h.recMu.Unlock()
		}
		return nil, nil
	})
	return New(h, mu), h
}

func (h *migrateReplayHost) MessageParams(_ context.Context, p assistantwire.SendParams, _ bool) (map[string]any, error) {
	h.recMu.Lock()
	h.msgParams = append(h.msgParams, maps.Clone(p.Params))
	h.recMu.Unlock()
	return p.Params, nil
}

func (h *migrateReplayHost) recorded() (msgParams, deviceSent []map[string]any) {
	h.recMu.Lock()
	defer h.recMu.Unlock()
	return append([]map[string]any(nil), h.msgParams...), append([]map[string]any(nil), h.deviceSent...)
}

func TestKeptMigrateAuthModePersistsAndReplays(t *testing.T) {
	for _, tc := range []struct {
		name     string
		code     string
		rawMode  string
		wantMode string
	}{
		{
			name:     "busy refusal replays canonical gemini-api-key across store reload",
			code:     assistantwire.CodeConversationBusy,
			rawMode:  " GEMINI-API-KEY ",
			wantMode: proto.AgyAuthModeGeminiAPIKey,
		},
		{
			name:     "compacting refusal replays canonical oauth across store reload",
			code:     assistantwire.CodeConversationCompacting,
			rawMode:  " OAuth ",
			wantMode: proto.AgyAuthModeOAuth,
		},
		{
			name:     "undelivered_ahead replays canonical gemini-api-key across store reload",
			code:     assistantwire.CodeUndeliveredAhead,
			rawMode:  proto.AgyAuthModeGeminiAPIKey,
			wantMode: proto.AgyAuthModeGeminiAPIKey,
		},
		{
			name:     "offline 5xx error replays canonical oauth across store reload",
			code:     "machine_offline",
			rawMode:  proto.AgyAuthModeOAuth,
			wantMode: proto.AgyAuthModeOAuth,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, h := newMigrateReplayBook(t)
			_, err := c.KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{
				MachineID: "server",
				SessionID: "conv1",
				Human:     true,
				Code:      tc.code,
				Params: map[string]any{
					"text":              "continue under new sign-in",
					"client_msg_id":     "msg-mig-1",
					"migrate_auth_mode": tc.rawMode,
					"live_snapshot":     "must-be-dropped",
				},
			})
			if err != nil {
				t.Fatalf("KeepUndelivered: %v", err)
			}

			// Reload from persisted MemStore to verify migrate_auth_mode survives manager restarts.
			reloaded := New(h, new(sync.Mutex))
			views, ok := reloaded.Views(context.Background())
			if !ok || len(views["conv1"]) != 1 {
				t.Fatalf("reloaded views = %+v (%v), want 1 entry", views, ok)
			}
			if got := views["conv1"][0].Params["migrate_auth_mode"]; got != tc.wantMode {
				t.Fatalf("persisted migrate_auth_mode = %#v, want %q", got, tc.wantMode)
			}
			if _, leaked := views["conv1"][0].Params["live_snapshot"]; leaked {
				t.Fatalf("live_snapshot leaked into persisted params: %#v", views["conv1"][0].Params)
			}

			reloaded.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
			if reloaded.HasKept(context.Background(), "conv1", "msg-mig-1") {
				t.Fatal("kept message remained after replay delivery")
			}

			msgParams, sent := h.recorded()
			if len(msgParams) != 1 || len(sent) != 1 {
				t.Fatalf("recorded msgParams=%d sent=%d, want 1 each", len(msgParams), len(sent))
			}
			if msgParams[0]["migrate_auth_mode"] != tc.wantMode {
				t.Fatalf("MessageParams migrate_auth_mode = %#v, want %q", msgParams[0]["migrate_auth_mode"], tc.wantMode)
			}
			if sent[0]["migrate_auth_mode"] != tc.wantMode || sent[0]["client_msg_id"] != "msg-mig-1" || sent[0]["recover_owner_input"] != true {
				t.Fatalf("DeviceSessionSend params = %#v, want migrate_auth_mode=%q and owner recovery mark", sent[0], tc.wantMode)
			}
		})
	}
}

func TestKeptMigrateAuthModeUncertainAndAuthRetry(t *testing.T) {
	t.Run("delivery_unknown owner Retry preserves migrate_auth_mode", func(t *testing.T) {
		c, h := newMigrateReplayBook(t)
		_, err := c.KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{
			MachineID: "server",
			SessionID: "conv1",
			Human:     true,
			Code:      assistantwire.CodeDeliveryUnknown,
			TriedAt:   time.Now().UTC().Add(-time.Minute),
			Params: map[string]any{
				"text":              "recover uncertain migrate",
				"client_msg_id":     "msg-unknown-mig",
				"migrate_auth_mode": proto.AgyAuthModeGeminiAPIKey,
			},
		})
		if err != nil {
			t.Fatalf("KeepUndelivered: %v", err)
		}

		// First look past LookUntil marks failed without blind resend.
		c.undeliveredPass(context.Background(), time.Now().UTC().Add(time.Hour))
		if _, sent := h.recorded(); len(sent) != 0 {
			t.Fatalf("uncertain delivery must not auto-resend before owner Retry, sent=%+v", sent)
		}

		c.Routes()
		retryRoute := h.Route("POST /api/v1/assistant/conversations/{id}/undelivered/{msg}/retry")
		req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/conv1/undelivered/msg-unknown-mig/retry", nil)
		req.SetPathValue("id", "conv1")
		req.SetPathValue("msg", "msg-unknown-mig")
		rec := httptest.NewRecorder()
		retryRoute(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("Retry status=%d body=%s", rec.Code, rec.Body)
		}

		c.undeliveredPass(context.Background(), time.Now().UTC().Add(2*time.Hour))
		msgParams, sent := h.recorded()
		if len(msgParams) != 1 || len(sent) != 1 {
			t.Fatalf("after owner Retry: msgParams=%d sent=%d, want 1 each", len(msgParams), len(sent))
		}
		if msgParams[0]["migrate_auth_mode"] != proto.AgyAuthModeGeminiAPIKey || sent[0]["migrate_auth_mode"] != proto.AgyAuthModeGeminiAPIKey {
			t.Fatalf("Retry dropped migrate_auth_mode: msgParams=%#v sent=%#v", msgParams[0], sent[0])
		}
	})

	t.Run("agy_not_logged_in owner Retry preserves migrate_auth_mode", func(t *testing.T) {
		c, h := newMigrateReplayBook(t)
		_, err := c.KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{
			MachineID: "server",
			SessionID: "conv1",
			Human:     true,
			Code:      proto.CodeAgyNotLoggedIn,
			Error:     "Authentication required",
			Launcher:  "agy",
			Params: map[string]any{
				"text":              "retry after oauth login",
				"client_msg_id":     "msg-auth-mig",
				"migrate_auth_mode": proto.AgyAuthModeOAuth,
			},
		})
		if err != nil {
			t.Fatalf("KeepUndelivered: %v", err)
		}

		c.undeliveredPass(context.Background(), time.Now().UTC().Add(time.Hour))
		if _, sent := h.recorded(); len(sent) != 0 {
			t.Fatalf("auth-required kept message must not auto-retry, sent=%+v", sent)
		}

		c.Routes()
		retryRoute := h.Route("POST /api/v1/assistant/conversations/{id}/undelivered/{msg}/retry")
		req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/conv1/undelivered/msg-auth-mig/retry", nil)
		req.SetPathValue("id", "conv1")
		req.SetPathValue("msg", "msg-auth-mig")
		rec := httptest.NewRecorder()
		retryRoute(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("Retry status=%d body=%s", rec.Code, rec.Body)
		}

		c.undeliveredPass(context.Background(), time.Now().UTC().Add(2*time.Hour))
		_, sent := h.recorded()
		if len(sent) != 1 || sent[0]["migrate_auth_mode"] != proto.AgyAuthModeOAuth {
			t.Fatalf("sent=%+v, want single replay with migrate_auth_mode=%q", sent, proto.AgyAuthModeOAuth)
		}
	})
}

func TestKeptMigrateAuthModeBoundaries(t *testing.T) {
	t.Run("non-human KeepUndelivered strips migrate_auth_mode before persistence and replay", func(t *testing.T) {
		c, h := newMigrateReplayBook(t)
		_, err := c.KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{
			MachineID: "server",
			SessionID: "conv1",
			Human:     false,
			Code:      assistantwire.CodeConversationBusy,
			Params: map[string]any{
				"text":              "automated send",
				"client_msg_id":     "msg-nonhuman",
				"migrate_auth_mode": proto.AgyAuthModeGeminiAPIKey,
			},
		})
		if err != nil {
			t.Fatalf("KeepUndelivered: %v", err)
		}
		views, _ := c.Views(context.Background())
		if _, exists := views["conv1"][0].Params["migrate_auth_mode"]; exists {
			t.Fatalf("non-human kept entry retained migrate_auth_mode: %#v", views["conv1"][0].Params)
		}
		c.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
		msgParams, sent := h.recorded()
		if len(msgParams) != 1 || len(sent) != 1 {
			t.Fatalf("recorded msgParams=%d sent=%d, want 1 each", len(msgParams), len(sent))
		}
		if _, exists := msgParams[0]["migrate_auth_mode"]; exists {
			t.Fatalf("non-human replay passed migrate_auth_mode to MessageParams: %#v", msgParams[0])
		}
		if _, exists := sent[0]["migrate_auth_mode"]; exists {
			t.Fatalf("non-human replay sent migrate_auth_mode to node: %#v", sent[0])
		}
	})

	t.Run("persisted store entries with non-human or invalid migrate_auth_mode fail closed on replay", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			human bool
			mode  any
		}{
			{name: "non-human tampered store record", human: false, mode: proto.AgyAuthModeGeminiAPIKey},
			{name: "human tampered unknown string", human: true, mode: "api-key"},
			{name: "human tampered non-string", human: true, mode: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				c, h := newMigrateReplayBook(t)
				now := time.Now().UTC()
				if err := h.Store().PutSetting(context.Background(), undeliveredKey, map[string][]KeptMessage{
					"conv1": {{
						ID:      "msg-tampered",
						Machine: "server",
						Session: "conv1",
						Human:   tc.human,
						At:      now,
						NextAt:  now.Add(-time.Second),
						State:   proto.UndeliveredWaiting,
						Params: map[string]any{
							"text":              "hello",
							"client_msg_id":     "msg-tampered",
							"migrate_auth_mode": tc.mode,
						},
					}},
				}); err != nil {
					t.Fatalf("PutSetting: %v", err)
				}
				c.undeliveredPass(context.Background(), now.Add(time.Minute))
				msgParams, sent := h.recorded()
				if len(msgParams) != 1 || len(sent) != 1 {
					t.Fatalf("recorded msgParams=%d sent=%d, want 1 each", len(msgParams), len(sent))
				}
				if _, exists := msgParams[0]["migrate_auth_mode"]; exists {
					t.Fatalf("MessageParams received forbidden/invalid migrate_auth_mode: %#v", msgParams[0])
				}
				if _, exists := sent[0]["migrate_auth_mode"]; exists {
					t.Fatalf("DeviceSessionSend received forbidden/invalid migrate_auth_mode: %#v", sent[0])
				}
			})
		}
	})

	t.Run("KeepRefused never carries migrate_auth_mode on replay", func(t *testing.T) {
		c, h := newMigrateReplayBook(t)
		raw, err := json.Marshal(assistantwire.HeldRefused{
			SessionID: "conv1",
			Reason:    "rewound",
			Message:   assistantwire.RewindHeld{Text: "after rewind", ClientMsgID: "orig-1"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := c.KeepRefused(context.Background(), "server", raw); err != nil {
			t.Fatalf("KeepRefused: %v", err)
		}
		views, _ := c.Views(context.Background())
		if len(views["conv1"]) != 1 {
			t.Fatalf("views = %+v", views)
		}
		if _, exists := views["conv1"][0].Params["migrate_auth_mode"]; exists {
			t.Fatalf("KeepRefused unexpectedly set migrate_auth_mode: %#v", views["conv1"][0].Params)
		}
		_ = h
	})

	t.Run("kept retry receives channel_mismatch if auth switched again", func(t *testing.T) {
		c, h := newMigrateReplayBook(t)
		h.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
			if method == assistantwire.DeviceSessionSend {
				h.recMu.Lock()
				h.deviceSent = append(h.deviceSent, maps.Clone(params.(map[string]any)))
				h.recMu.Unlock()
				return nil, &rpc.Error{Code: proto.CodeAgyChannelMismatch, Message: "mismatch", Data: json.RawMessage(`{"delivered":"none","retryable":false}`)}
			}
			return nil, nil
		})
		_, err := c.KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{
			MachineID: "server",
			SessionID: "conv1",
			Human:     true,
			Code:      assistantwire.CodeConversationBusy,
			Params: map[string]any{
				"text":              "switch",
				"client_msg_id":     "msg-mismatch",
				"migrate_auth_mode": proto.AgyAuthModeGeminiAPIKey,
			},
		})
		if err != nil {
			t.Fatalf("KeepUndelivered: %v", err)
		}
		c.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
		_, sent := h.recorded()
		if len(sent) != 1 || sent[0]["migrate_auth_mode"] != proto.AgyAuthModeGeminiAPIKey {
			t.Fatalf("sent=%+v, want replay carrying migrate_auth_mode=%q", sent, proto.AgyAuthModeGeminiAPIKey)
		}
	})
}

func TestRapidKeptMigrateAuthModeInvariants(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		human := rapid.Bool().Draw(rt, "human")
		kind := rapid.SampledFrom([]string{"absent", "nil", "blank", "oauth", "gemini-api-key", "bad-string", "bad-type"}).Draw(rt, "kind")
		code := rapid.SampledFrom([]string{
			assistantwire.CodeConversationBusy,
			assistantwire.CodeConversationCompacting,
			assistantwire.CodeUndeliveredAhead,
			"machine_offline",
		}).Draw(rt, "code")

		params := map[string]any{
			"text":          "ping",
			"client_msg_id": "rapid-msg",
		}
		var canonical string
		switch kind {
		case "nil":
			params["migrate_auth_mode"] = nil
		case "blank":
			params["migrate_auth_mode"] = rapid.SampledFrom([]string{"", " ", "\t"}).Draw(rt, "blank")
		case "oauth":
			params["migrate_auth_mode"] = rapid.SampledFrom([]string{"oauth", "OAUTH", " OAuth "}).Draw(rt, "oauth")
			canonical = proto.AgyAuthModeOAuth
		case "gemini-api-key":
			params["migrate_auth_mode"] = rapid.SampledFrom([]string{"gemini-api-key", "GEMINI-API-KEY", " Gemini-API-Key "}).Draw(rt, "apiKey")
			canonical = proto.AgyAuthModeGeminiAPIKey
		case "bad-string":
			params["migrate_auth_mode"] = rapid.String().Filter(func(s string) bool {
				trim := strings.ToLower(strings.TrimSpace(s))
				return trim != proto.AgyAuthModeOAuth && trim != proto.AgyAuthModeGeminiAPIKey
			}).Draw(rt, "badString")
		case "bad-type":
			params["migrate_auth_mode"] = rapid.SampledFrom([]any{true, 7, []any{"oauth"}}).Draw(rt, "badType")
		}

		c, h := newMigrateReplayBook(t)
		if _, err := c.KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{
			MachineID: "server",
			SessionID: "conv1",
			Human:     human,
			Code:      code,
			Params:    params,
		}); err != nil {
			rt.Fatalf("KeepUndelivered: %v", err)
		}

		reloaded := New(h, new(sync.Mutex))
		reloaded.undeliveredPass(context.Background(), time.Now().Add(time.Hour))
		msgParams, sent := h.recorded()
		if len(msgParams) != 1 || len(sent) != 1 {
			rt.Fatalf("recorded msgParams=%d sent=%d, want 1 each", len(msgParams), len(sent))
		}

		wantKept := human && canonical != ""
		if !wantKept {
			if _, exists := msgParams[0]["migrate_auth_mode"]; exists {
				rt.Fatalf("human=%v kind=%s: unexpected migrate_auth_mode in MessageParams: %#v", human, kind, msgParams[0])
			}
			if _, exists := sent[0]["migrate_auth_mode"]; exists {
				rt.Fatalf("human=%v kind=%s: unexpected migrate_auth_mode in DeviceSessionSend: %#v", human, kind, sent[0])
			}
		} else {
			if msgParams[0]["migrate_auth_mode"] != canonical || sent[0]["migrate_auth_mode"] != canonical {
				rt.Fatalf("human=%v kind=%s: got msgParams=%#v sent=%#v, want %q", human, kind, msgParams[0]["migrate_auth_mode"], sent[0]["migrate_auth_mode"], canonical)
			}
		}
	})
}
