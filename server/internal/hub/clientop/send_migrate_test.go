package clientop

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestValidateSendControls(t *testing.T) {
	t.Run("steer validation", func(t *testing.T) {
		p := map[string]any{"steer": true}
		if st, code, key := ValidateSendControls(p, true); st != 0 || code != "" || key != "" {
			t.Fatalf("valid steer returned (%d, %q, %q)", st, code, key)
		}
		st, code, key := ValidateSendControls(map[string]any{"steer": "yes"}, true)
		if st != http.StatusBadRequest || code != "invalid_steer" || key != "hub-send.invalid_steer" {
			t.Fatalf("invalid steer returned (%d, %q, %q)", st, code, key)
		}
	})

	t.Run("migrate_auth_mode empty or nil is stripped even when migration is disallowed", func(t *testing.T) {
		for _, val := range []any{nil, "", "   \t "} {
			p := map[string]any{"text": "hi", "migrate_auth_mode": val}
			if st, code, key := ValidateSendControls(p, false); st != 0 || code != "" || key != "" {
				t.Fatalf("empty migrate_auth_mode (%#v) returned (%d, %q, %q)", val, st, code, key)
			}
			if _, exists := p["migrate_auth_mode"]; exists {
				t.Fatalf("empty migrate_auth_mode (%#v) was not deleted: %v", val, p)
			}
		}
	})

	t.Run("valid migrate_auth_mode canonicalizes for owner and forbids non-owner", func(t *testing.T) {
		for _, tc := range []struct {
			in   string
			want string
		}{
			{"oauth", proto.AgyAuthModeOAuth},
			{" OAuth ", proto.AgyAuthModeOAuth},
			{"gemini-api-key", proto.AgyAuthModeGeminiAPIKey},
			{" GEMINI-API-KEY ", proto.AgyAuthModeGeminiAPIKey},
		} {
			p := map[string]any{"text": "hi", "migrate_auth_mode": tc.in}
			if st, code, key := ValidateSendControls(p, true); st != 0 || code != "" || key != "" {
				t.Fatalf("owner migrate %q returned (%d, %q, %q)", tc.in, st, code, key)
			}
			if p["migrate_auth_mode"] != tc.want {
				t.Fatalf("canonicalized mode = %#v, want %q", p["migrate_auth_mode"], tc.want)
			}
			blocked := map[string]any{"text": "hi", "migrate_auth_mode": tc.in}
			st, code, key := ValidateSendControls(blocked, false)
			if st != http.StatusForbidden || code != "forbidden" || key != "hub-send.migrate_forbidden" {
				t.Fatalf("non-owner migrate %q returned (%d, %q, %q)", tc.in, st, code, key)
			}
		}
	})

	t.Run("invalid migrate_auth_mode fails with 400", func(t *testing.T) {
		for _, bad := range []any{true, 42, []string{"oauth"}, "api-key", "native", "corp"} {
			for _, allow := range []bool{true, false} {
				st, code, key := ValidateSendControls(map[string]any{"migrate_auth_mode": bad}, allow)
				if st != http.StatusBadRequest || code != "invalid_migrate_auth_mode" || key != "hub-send.invalid_migrate_auth_mode" {
					t.Fatalf("bad=%#v allow=%v returned (%d, %q, %q)", bad, allow, st, code, key)
				}
			}
		}
	})
}

func TestRapidValidateSendControlsInvariants(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		allowMigrate := rapid.Bool().Draw(t, "allowMigrate")
		steerKind := rapid.SampledFrom([]string{"absent", "bool", "bad"}).Draw(t, "steerKind")
		migrateKind := rapid.SampledFrom([]string{"absent", "nil", "blank", "oauth", "gemini-api-key", "bad-string", "bad-type"}).Draw(t, "migrateKind")

		p := map[string]any{"text": "ping"}
		switch steerKind {
		case "bool":
			p["steer"] = rapid.Bool().Draw(t, "steerBool")
		case "bad":
			p["steer"] = rapid.SampledFrom([]any{"true", 1, nil, []any{}}).Draw(t, "steerBad")
		}
		switch migrateKind {
		case "nil":
			p["migrate_auth_mode"] = nil
		case "blank":
			p["migrate_auth_mode"] = rapid.SampledFrom([]string{"", " ", "\t\n"}).Draw(t, "blank")
		case "oauth":
			p["migrate_auth_mode"] = rapid.SampledFrom([]string{"oauth", "OAUTH", " OAuth "}).Draw(t, "oauth")
		case "gemini-api-key":
			p["migrate_auth_mode"] = rapid.SampledFrom([]string{"gemini-api-key", "GEMINI-API-KEY", " Gemini-API-Key "}).Draw(t, "apiKey")
		case "bad-string":
			p["migrate_auth_mode"] = rapid.String().Filter(func(s string) bool {
				trim := strings.ToLower(strings.TrimSpace(s))
				return trim != "" && trim != proto.AgyAuthModeOAuth && trim != proto.AgyAuthModeGeminiAPIKey
			}).Draw(t, "badMode")
		case "bad-type":
			p["migrate_auth_mode"] = rapid.SampledFrom([]any{true, 0, map[string]any{}, []string{}}).Draw(t, "badType")
		}

		st, code, key := ValidateSendControls(p, allowMigrate)
		if steerKind == "bad" {
			if st != http.StatusBadRequest || code != "invalid_steer" || key != "hub-send.invalid_steer" {
				t.Fatalf("bad steer: got (%d, %q, %q)", st, code, key)
			}
			return
		}
		switch migrateKind {
		case "absent", "nil", "blank":
			if st != 0 || code != "" || key != "" {
				t.Fatalf("absent/empty migrate: got (%d, %q, %q)", st, code, key)
			}
			if _, exists := p["migrate_auth_mode"]; exists {
				t.Fatalf("empty migrate_auth_mode left in params: %v", p)
			}
		case "bad-string", "bad-type":
			if st != http.StatusBadRequest || code != "invalid_migrate_auth_mode" || key != "hub-send.invalid_migrate_auth_mode" {
				t.Fatalf("bad migrate (%s): got (%d, %q, %q)", migrateKind, st, code, key)
			}
		case "oauth", "gemini-api-key":
			if !allowMigrate {
				if st != http.StatusForbidden || code != "forbidden" || key != "hub-send.migrate_forbidden" {
					t.Fatalf("disallowed migrate: got (%d, %q, %q)", st, code, key)
				}
			} else {
				if st != 0 || code != "" || key != "" || p["migrate_auth_mode"] != migrateKind {
					t.Fatalf("allowed migrate (%s): got (%d, %q, %q) val=%#v", migrateKind, st, code, key, p["migrate_auth_mode"])
				}
			}
		}
	})
}

func TestKeepableMessageMigrateAuthMode(t *testing.T) {
	t.Run("preserves canonical native migrate_auth_mode and strips non-whitelisted fields", func(t *testing.T) {
		for _, tc := range []struct {
			in   string
			want string
		}{
			{"oauth", proto.AgyAuthModeOAuth},
			{" OAuth ", proto.AgyAuthModeOAuth},
			{"gemini-api-key", proto.AgyAuthModeGeminiAPIKey},
			{" GEMINI-API-KEY ", proto.AgyAuthModeGeminiAPIKey},
		} {
			got := KeepableMessage(context.Background(), map[string]any{
				"text":                "resume conversation",
				"client_msg_id":       "m-1",
				"launcher":            "agy",
				"model":               "gemini-2.5-pro",
				"effort":              "high",
				"migrate_auth_mode":   tc.in,
				"live_snapshot":       "must-not-keep",
				"recover_owner_input": true,
				"steer":               false,
			}, true)
			if got["migrate_auth_mode"] != tc.want {
				t.Fatalf("in=%q: migrate_auth_mode=%#v, want %q", tc.in, got["migrate_auth_mode"], tc.want)
			}
			if got["text"] != "resume conversation" || got["client_msg_id"] != "m-1" || got["launcher"] != "agy" || got["model"] != "gemini-2.5-pro" || got["effort"] != "high" {
				t.Fatalf("in=%q: standard fields altered: %#v", tc.in, got)
			}
			for _, dropped := range []string{"live_snapshot", "recover_owner_input", "steer"} {
				if _, exists := got[dropped]; exists {
					t.Fatalf("in=%q: non-whitelisted field %q leaked into kept params: %#v", tc.in, dropped, got)
				}
			}
		}
	})

	t.Run("drops absent, empty, non-string, and unknown migrate_auth_mode fail-closed", func(t *testing.T) {
		for _, bad := range []any{nil, "", "   ", true, 42, []string{"oauth"}, map[string]any{"mode": "oauth"}, "api-key", "agy@work", "native"} {
			got := KeepableMessage(context.Background(), map[string]any{
				"text":              "hello",
				"client_msg_id":     "m-bad",
				"migrate_auth_mode": bad,
			}, true)
			if _, exists := got["migrate_auth_mode"]; exists {
				t.Fatalf("bad=%#v: unexpected migrate_auth_mode kept: %#v", bad, got)
			}
		}
		got := KeepableMessage(context.Background(), map[string]any{"text": "hello", "client_msg_id": "m-absent"}, true)
		if _, exists := got["migrate_auth_mode"]; exists {
			t.Fatalf("absent migrate_auth_mode unexpectedly populated: %#v", got)
		}
	})
}

func TestRapidKeepableMessageMigrateAuthMode(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		kind := rapid.SampledFrom([]string{"absent", "nil", "blank", "oauth", "gemini-api-key", "bad-string", "bad-type"}).Draw(t, "kind")
		extraKey := rapid.SampledFrom([]string{"live_snapshot", "steer", "recover_owner_input", "public", "channel"}).Draw(t, "extraKey")
		in := map[string]any{
			"text":          "msg",
			"client_msg_id": "id-1",
			extraKey:        "drop-me",
		}
		var wantMode string
		switch kind {
		case "nil":
			in["migrate_auth_mode"] = nil
		case "blank":
			in["migrate_auth_mode"] = rapid.SampledFrom([]string{"", " ", "\t\n"}).Draw(t, "blank")
		case "oauth":
			in["migrate_auth_mode"] = rapid.SampledFrom([]string{"oauth", "OAUTH", " OAuth "}).Draw(t, "oauth")
			wantMode = proto.AgyAuthModeOAuth
		case "gemini-api-key":
			in["migrate_auth_mode"] = rapid.SampledFrom([]string{"gemini-api-key", "GEMINI-API-KEY", " Gemini-API-Key "}).Draw(t, "apiKey")
			wantMode = proto.AgyAuthModeGeminiAPIKey
		case "bad-string":
			in["migrate_auth_mode"] = rapid.String().Filter(func(s string) bool {
				trim := strings.ToLower(strings.TrimSpace(s))
				return trim != proto.AgyAuthModeOAuth && trim != proto.AgyAuthModeGeminiAPIKey
			}).Draw(t, "badString")
		case "bad-type":
			in["migrate_auth_mode"] = rapid.SampledFrom([]any{true, 7, []any{"oauth"}, map[string]any{}}).Draw(t, "badType")
		}

		got := KeepableMessage(context.Background(), in, true)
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
