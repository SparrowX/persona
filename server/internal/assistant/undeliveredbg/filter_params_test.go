package undeliveredbg

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestFilterParamsMigrateAuthMode(t *testing.T) {
	t.Run("preserves canonical native migrate_auth_mode and drops unknown keys", func(t *testing.T) {
		for _, tc := range []struct {
			in   string
			want string
		}{
			{"oauth", proto.AgyAuthModeOAuth},
			{" OAuth ", proto.AgyAuthModeOAuth},
			{"gemini-api-key", proto.AgyAuthModeGeminiAPIKey},
			{" GEMINI-API-KEY ", proto.AgyAuthModeGeminiAPIKey},
		} {
			got, err := FilterParams(map[string]any{
				"text":                "resume turn",
				"client_msg_id":       "m-1",
				"launcher":            "agy",
				"public":              false,
				"migrate_auth_mode":   tc.in,
				"live_snapshot":       "drop-me",
				"recover_owner_input": true,
			}, 4096, assistantwire.CodeBadRequest)
			if err != nil {
				t.Fatalf("FilterParams(%q): %v", tc.in, err)
			}
			if got["migrate_auth_mode"] != tc.want {
				t.Fatalf("in=%q: migrate_auth_mode=%#v, want %q", tc.in, got["migrate_auth_mode"], tc.want)
			}
			if _, leaked := got["live_snapshot"]; leaked {
				t.Fatalf("live_snapshot leaked: %#v", got)
			}
			if _, leaked := got["recover_owner_input"]; leaked {
				t.Fatalf("recover_owner_input leaked: %#v", got)
			}
		}
	})

	t.Run("drops invalid, empty, or non-string migrate_auth_mode fail-closed", func(t *testing.T) {
		for _, bad := range []any{nil, "", "   ", true, 123, []string{"oauth"}, map[string]any{"x": 1}, "api-key", "agy@work", "native"} {
			got, err := FilterParams(map[string]any{
				"text":              "hello",
				"client_msg_id":     "m-bad",
				"migrate_auth_mode": bad,
			}, 4096, assistantwire.CodeBadRequest)
			if err != nil {
				t.Fatalf("FilterParams(bad=%#v): %v", bad, err)
			}
			if _, exists := got["migrate_auth_mode"]; exists {
				t.Fatalf("bad=%#v: unexpected migrate_auth_mode retained: %#v", bad, got)
			}
		}
	})

	t.Run("size limit still applies when migrate_auth_mode is included", func(t *testing.T) {
		if _, err := FilterParams(map[string]any{
			"text":              "hi",
			"client_msg_id":     "m-size",
			"migrate_auth_mode": proto.AgyAuthModeGeminiAPIKey,
		}, 16, assistantwire.CodeBadRequest); err == nil {
			t.Fatal("expected size limit error when filtered params exceed maxBytes")
		}
	})
}

func TestRapidFilterParamsMigrateAuthMode(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		kind := rapid.SampledFrom([]string{"absent", "nil", "blank", "oauth", "gemini-api-key", "bad-string", "bad-type"}).Draw(t, "kind")
		extraKey := rapid.SampledFrom([]string{"live_snapshot", "channel", "steer", "recover_owner_input", "source"}).Draw(t, "extraKey")
		raw := map[string]any{
			"text":          "msg",
			"client_msg_id": "id-1",
			extraKey:        "drop-me",
		}
		var wantMode string
		switch kind {
		case "nil":
			raw["migrate_auth_mode"] = nil
		case "blank":
			raw["migrate_auth_mode"] = rapid.SampledFrom([]string{"", " ", "\t\n"}).Draw(t, "blank")
		case "oauth":
			raw["migrate_auth_mode"] = rapid.SampledFrom([]string{"oauth", "OAUTH", " OAuth "}).Draw(t, "oauth")
			wantMode = proto.AgyAuthModeOAuth
		case "gemini-api-key":
			raw["migrate_auth_mode"] = rapid.SampledFrom([]string{"gemini-api-key", "GEMINI-API-KEY", " Gemini-API-Key "}).Draw(t, "apiKey")
			wantMode = proto.AgyAuthModeGeminiAPIKey
		case "bad-string":
			raw["migrate_auth_mode"] = rapid.String().Filter(func(s string) bool {
				trim := strings.ToLower(strings.TrimSpace(s))
				return trim != proto.AgyAuthModeOAuth && trim != proto.AgyAuthModeGeminiAPIKey
			}).Draw(t, "badString")
		case "bad-type":
			raw["migrate_auth_mode"] = rapid.SampledFrom([]any{false, 99, []any{"oauth"}, map[string]any{}}).Draw(t, "badType")
		}

		got, err := FilterParams(raw, 4096, assistantwire.CodeBadRequest)
		if err != nil {
			t.Fatalf("FilterParams(%s): %v", kind, err)
		}
		if _, leaked := got[extraKey]; leaked {
			t.Fatalf("non-whitelisted key %q leaked: %#v", extraKey, got)
		}
		if wantMode == "" {
			if _, exists := got["migrate_auth_mode"]; exists {
				t.Fatalf("kind=%s: expected migrate_auth_mode omitted, got %#v", kind, got["migrate_auth_mode"])
			}
		} else if got["migrate_auth_mode"] != wantMode {
			t.Fatalf("kind=%s: migrate_auth_mode=%#v, want %q", kind, got["migrate_auth_mode"], wantMode)
		}
	})
}
