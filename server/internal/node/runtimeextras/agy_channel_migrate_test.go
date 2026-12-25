package runtimeextras

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

func TestNormalizeAgyChannelRefusal(t *testing.T) {
	for _, code := range []string{proto.CodeAgyChannelRequired, proto.CodeAgyChannelMismatch} {
		legacy := &rpc.Error{Code: code, Message: "bare refusal"}
		var receipts sessionexec.Deliveries
		err := receipts.Once("send-1", func() error {
			return NormalizeAgyPreExecError(true, legacy, "agy")
		})
		var refusal *rpc.Error
		if !errors.As(err, &refusal) || refusal.Code != code || !sessionexec.ConfirmedNotDelivered(err) {
			t.Fatalf("normalized %s = %+v, want confirmed non-delivery", code, err)
		}
		if prior, _ := receipts.Completed("send-1"); prior != nil {
			t.Fatalf("cached a refused %s send", code)
		}
		if NormalizeAgyPreExecError(false, legacy, "claude") != legacy {
			t.Fatalf("modified non-Antigravity %s refusal", code)
		}
		detailed := &rpc.Error{
			Code:    code,
			Message: "detailed",
			Data:    json.RawMessage(`{"delivered":"none","retryable":false,"reason":"sign_in_changed","migratable":true}`),
		}
		if got := NormalizeAgyPreExecError(true, detailed, "agy"); got != detailed {
			t.Fatalf("altered structured %s refusal: %+v", code, got)
		}
		for _, raw := range []string{`{"delivered":"unknown"}`, `{"delivered":"yes"}`} {
			uncertain := &rpc.Error{Code: code, Data: json.RawMessage(raw)}
			if NormalizeAgyPreExecError(true, uncertain, "agy") != uncertain {
				t.Fatalf("downgraded delivery evidence for %s: %s", code, raw)
			}
		}
	}
}

func TestWithAgyMigrateAuthMode(t *testing.T) {
	base := context.Background()
	for _, raw := range []string{
		``,
		`{}`,
		`{"text":"hi"}`,
		`{"migrate_auth_mode":null}`,
		`{"migrate_auth_mode":""}`,
		`{"migrate_auth_mode":"   "}`,
		`not-json`,
	} {
		ctx := WithAgyMigrateAuthMode(base, json.RawMessage(raw))
		if HasAgyMigrateAuthMode(ctx) {
			t.Fatalf("WithAgyMigrateAuthMode(%s) unexpectedly marked present", raw)
		}
	}

	for _, tc := range []struct {
		raw  string
		want string
	}{
		{`{"migrate_auth_mode":"gemini-api-key"}`, proto.AgyAuthModeGeminiAPIKey},
		{`{"migrate_auth_mode":" OAuth "}`, proto.AgyAuthModeOAuth},
	} {
		ctx := WithAgyMigrateAuthMode(base, json.RawMessage(tc.raw))
		if !HasAgyMigrateAuthMode(ctx) {
			t.Fatalf("WithAgyMigrateAuthMode(%s) not marked present", tc.raw)
		}
		params := map[string]any{"native_channel": true}
		if err := ApplyAgyNativeMigrateFromContext(ctx, true, false, params); err != nil {
			t.Fatalf("ApplyAgyNativeMigrateFromContext(%s): %v", tc.raw, err)
		}
		spec, ok := params["channel"].(*panebind.ChannelSpec)
		if !ok || spec == nil || spec.ID != "native" || spec.AuthMode != tc.want || !spec.Migrate || len(spec.Env) != 0 {
			t.Fatalf("channel spec for %s = %#v", tc.raw, params["channel"])
		}
		if _, has := params["native_channel"]; has {
			t.Fatalf("native_channel not cleared when applying migrate spec: %v", params)
		}
	}

	for _, bad := range []string{
		`{"migrate_auth_mode":true}`,
		`{"migrate_auth_mode":123}`,
		`{"migrate_auth_mode":["oauth"]}`,
		`{"migrate_auth_mode":"unknown"}`,
	} {
		ctx := WithAgyMigrateAuthMode(base, json.RawMessage(bad))
		if !HasAgyMigrateAuthMode(ctx) {
			t.Fatalf("WithAgyMigrateAuthMode(%s) must be present so downstream fails closed", bad)
		}
		err := ApplyAgyNativeMigrateFromContext(ctx, true, false, map[string]any{})
		var re *rpc.Error
		if !errors.As(err, &re) || re.Code != "bad_request" || !sessionexec.ConfirmedNotDelivered(err) {
			t.Fatalf("ApplyAgyNativeMigrateFromContext(%s) = %+v, want undelivered bad_request", bad, err)
		}
	}
}

func TestApplyAgyChannelMigrationBoundaries(t *testing.T) {
	ctx := WithAgyMigrateAuthMode(context.Background(), json.RawMessage(`{"migrate_auth_mode":"gemini-api-key"}`))
	managed := &panebind.ChannelSpec{ID: "corp", AuthMode: "oauth", Rev: "r1"}

	t.Run("runtime send rejects non-agy, forbidden, and existing managed channels", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			isAgy     bool
			forbidden bool
			params    map[string]any
		}{
			{"non-agy", false, false, map[string]any{}},
			{"forbidden", true, true, map[string]any{}},
			{"nil params", true, false, nil},
			{"managed channel already set", true, false, map[string]any{"channel": managed}},
		} {
			err := ApplyAgyNativeMigrateFromContext(ctx, tc.isAgy, tc.forbidden, tc.params)
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != proto.CodeAgyChannelMismatch || !sessionexec.ConfirmedNotDelivered(err) {
				t.Fatalf("%s: got %+v, want undelivered channel_mismatch", tc.name, err)
			}
			if tc.name == "managed channel already set" && tc.params["channel"] != managed {
				t.Fatalf("managed channel was overwritten: %#v", tc.params["channel"])
			}
		}
	})

	t.Run("assistant turn attaches migrate only for existing native owner sessions", func(t *testing.T) {
		turn := map[string]any{"native_channel": true}
		if err := ApplyAgyAssistantChannelFromContext(ctx, turn, true, false, false, false, nil); err != nil {
			t.Fatalf("valid assistant migrate: %v", err)
		}
		spec, ok := turn["channel"].(*panebind.ChannelSpec)
		if !ok || spec.ID != "native" || spec.AuthMode != proto.AgyAuthModeGeminiAPIKey || !spec.Migrate {
			t.Fatalf("assistant migrate spec = %#v", turn["channel"])
		}
		if _, has := turn["native_channel"]; has {
			t.Fatalf("native_channel remained on migrated assistant turn: %v", turn)
		}

		for _, tc := range []struct {
			name        string
			isAgy       bool
			startedNew  bool
			noOwnerData bool
			ch          *panebind.ChannelSpec
		}{
			{"non-agy", false, false, false, nil},
			{"started new", true, true, false, nil},
			{"visitor/noOwnerData", true, false, true, nil},
			{"managed launcher", true, false, false, managed},
		} {
			blocked := map[string]any{}
			err := ApplyAgyAssistantChannelFromContext(ctx, blocked, tc.isAgy, tc.startedNew, tc.noOwnerData, true, tc.ch)
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != proto.CodeAgyChannelMismatch || !sessionexec.ConfirmedNotDelivered(err) {
				t.Fatalf("%s: got %+v, want undelivered channel_mismatch", tc.name, err)
			}
			if _, has := blocked["channel"]; has {
				t.Fatalf("%s: blocked call attached channel: %v", tc.name, blocked)
			}
		}
	})

	t.Run("assistant turn without migrate preserves existing channel and native_channel routing", func(t *testing.T) {
		turnManaged := map[string]any{}
		if err := ApplyAgyAssistantChannelFromContext(context.Background(), turnManaged, true, false, false, true, managed); err != nil {
			t.Fatal(err)
		}
		if turnManaged["channel"] != managed || turnManaged["native_channel"] != nil {
			t.Fatalf("managed assistant turn = %v", turnManaged)
		}
		turnSwitch := map[string]any{}
		if err := ApplyAgyAssistantChannelFromContext(context.Background(), turnSwitch, true, false, false, true, nil); err != nil {
			t.Fatal(err)
		}
		if turnSwitch["native_channel"] != true || turnSwitch["channel"] != nil {
			t.Fatalf("launcher-changed native turn = %v", turnSwitch)
		}
	})
}

func TestRapidAgyMigrateRoutingInvariants(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		modeKind := rapid.SampledFrom([]string{"absent", "null", "empty", "oauth", "gemini-api-key", "bad-string", "bad-type"}).Draw(t, "modeKind")
		var raw json.RawMessage
		switch modeKind {
		case "absent":
			raw = json.RawMessage(`{"text":"hello"}`)
		case "null":
			raw = json.RawMessage(`{"migrate_auth_mode":null}`)
		case "empty":
			raw = json.RawMessage(`{"migrate_auth_mode":"   "}`)
		case "oauth":
			raw = json.RawMessage(`{"migrate_auth_mode":" OAuth "}`)
		case "gemini-api-key":
			raw = json.RawMessage(`{"migrate_auth_mode":"GEMINI-API-KEY"}`)
		case "bad-string":
			s := rapid.String().Filter(func(v string) bool {
				trim := strings.ToLower(strings.TrimSpace(v))
				return trim != "" && trim != proto.AgyAuthModeOAuth && trim != proto.AgyAuthModeGeminiAPIKey
			}).Draw(t, "badString")
			b, _ := json.Marshal(map[string]any{"migrate_auth_mode": s})
			raw = b
		case "bad-type":
			raw = rapid.SampledFrom([]json.RawMessage{
				json.RawMessage(`{"migrate_auth_mode":42}`),
				json.RawMessage(`{"migrate_auth_mode":false}`),
				json.RawMessage(`{"migrate_auth_mode":{}}`),
			}).Draw(t, "badType")
		}

		ctx := WithAgyMigrateAuthMode(context.Background(), raw)
		isAgy := rapid.Bool().Draw(t, "isAgy")
		forbidden := rapid.Bool().Draw(t, "forbidden")
		startedNew := rapid.Bool().Draw(t, "startedNew")
		noOwnerData := rapid.Bool().Draw(t, "noOwnerData")
		launcherChanged := rapid.Bool().Draw(t, "launcherChanged")
		hasManaged := rapid.Bool().Draw(t, "hasManaged")
		managed := &panebind.ChannelSpec{ID: "corp", AuthMode: "oauth", Rev: "r1"}

		params := map[string]any{}
		if hasManaged {
			params["channel"] = managed
		}
		errRuntime := ApplyAgyNativeMigrateFromContext(ctx, isAgy, forbidden, params)
		switch modeKind {
		case "absent", "null", "empty":
			if HasAgyMigrateAuthMode(ctx) || errRuntime != nil {
				t.Fatalf("absent/empty modeKind=%s unexpectedly triggered: present=%v err=%v", modeKind, HasAgyMigrateAuthMode(ctx), errRuntime)
			}
		case "bad-string", "bad-type":
			var re *rpc.Error
			if !errors.As(errRuntime, &re) || re.Code != "bad_request" || !sessionexec.ConfirmedNotDelivered(errRuntime) {
				t.Fatalf("invalid runtime migrate must fail closed with bad_request: %+v", errRuntime)
			}
		default:
			if !isAgy || forbidden || hasManaged {
				var re *rpc.Error
				if !errors.As(errRuntime, &re) || re.Code != proto.CodeAgyChannelMismatch || !sessionexec.ConfirmedNotDelivered(errRuntime) {
					t.Fatalf("disallowed runtime migrate must fail closed with channel_mismatch: %+v", errRuntime)
				}
				if hasManaged && params["channel"] != managed {
					t.Fatalf("managed channel mutated on refusal")
				}
			} else {
				if errRuntime != nil {
					t.Fatalf("valid runtime migrate failed: %v", errRuntime)
				}
				spec, _ := params["channel"].(*panebind.ChannelSpec)
				if spec == nil || spec.ID != "native" || spec.AuthMode != modeKind || !spec.Migrate || len(spec.Env) != 0 {
					t.Fatalf("unexpected runtime spec: %+v", spec)
				}
			}
		}

		turn := map[string]any{}
		var agyCh *panebind.ChannelSpec
		if hasManaged {
			agyCh = managed
		}
		errAsst := ApplyAgyAssistantChannelFromContext(ctx, turn, isAgy, startedNew, noOwnerData, launcherChanged, agyCh)
		switch modeKind {
		case "absent", "null", "empty":
			if errAsst != nil {
				t.Fatalf("absent/empty assistant modeKind=%s failed: %v", modeKind, errAsst)
			}
			if hasManaged && turn["channel"] != managed {
				t.Fatalf("managed assistant channel lost")
			}
			if !hasManaged && isAgy && !startedNew && launcherChanged && turn["native_channel"] != true {
				t.Fatalf("native_channel flag lost")
			}
		case "bad-string", "bad-type":
			var re *rpc.Error
			if !errors.As(errAsst, &re) || re.Code != "bad_request" || !sessionexec.ConfirmedNotDelivered(errAsst) {
				t.Fatalf("invalid assistant migrate must fail closed with bad_request: %+v", errAsst)
			}
		default:
			if !isAgy || startedNew || noOwnerData || hasManaged {
				var re *rpc.Error
				if !errors.As(errAsst, &re) || re.Code != proto.CodeAgyChannelMismatch || !sessionexec.ConfirmedNotDelivered(errAsst) {
					t.Fatalf("disallowed assistant migrate must fail closed with channel_mismatch: %+v", errAsst)
				}
			} else {
				if errAsst != nil {
					t.Fatalf("valid assistant migrate failed: %v", errAsst)
				}
				spec, _ := turn["channel"].(*panebind.ChannelSpec)
				if spec == nil || spec.ID != "native" || spec.AuthMode != modeKind || !spec.Migrate || len(spec.Env) != 0 {
					t.Fatalf("unexpected assistant spec: %+v", spec)
				}
				if _, hasNative := turn["native_channel"]; hasNative {
					t.Fatalf("native_channel must not coexist with migrate channel")
				}
			}
		}
	})
}
