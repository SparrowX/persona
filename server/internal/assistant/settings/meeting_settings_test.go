package settings

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestMeetingCompanionDefaultsAndProjection(t *testing.T) {
	var zero MeetingCompanionSettings
	view := MeetingCompanionProjection(zero)
	if view.MeetingLiveExplainer {
		t.Fatal("meeting_live_explainer must default to false")
	}
	if view.MeetingLiveExplainerContext != "" {
		t.Fatalf("meeting_live_explainer_context default = %q, want empty", view.MeetingLiveExplainerContext)
	}
	if !view.MeetingPrivateAskEnabled {
		t.Fatal("meeting_private_ask_enabled must default to true for backward compatibility")
	}
	if view.MeetingPrivateAskMode != string(assistantwire.PrivateAskModeDirect) {
		t.Fatalf("meeting_private_ask_mode default = %q, want %q", view.MeetingPrivateAskMode, assistantwire.PrivateAskModeDirect)
	}
}

func TestDecodeMeetingCompanionPatch(t *testing.T) {
	var dst MeetingCompanionSettings
	code, err := DecodeMeetingCompanionPatch(
		&dst,
		json.RawMessage(`true`),
		json.RawMessage(`"  Focus on distributed consensus\r\nand storage engines  "`),
		json.RawMessage(`false`),
		json.RawMessage(`"main_chat"`),
	)
	if code != "" || err != nil {
		t.Fatalf("valid patch failed: code=%q err=%v", code, err)
	}
	var saved MeetingCompanionSettings
	ApplyMeetingCompanionPatch(&saved, dst)
	view := MeetingCompanionProjection(saved)
	if !view.MeetingLiveExplainer || view.MeetingPrivateAskEnabled || view.MeetingPrivateAskMode != string(assistantwire.PrivateAskModeMainChat) {
		t.Fatalf("unexpected projection: %+v", view)
	}
	if view.MeetingLiveExplainerContext != "Focus on distributed consensus\nand storage engines" {
		t.Fatalf("normalized context = %q", view.MeetingLiveExplainerContext)
	}

	// Partial patch preserves untouched fields.
	var partial MeetingCompanionSettings
	code, err = DecodeMeetingCompanionPatch(&partial, nil, nil, nil, json.RawMessage(`"direct"`))
	if code != "" || err != nil {
		t.Fatalf("partial patch failed: code=%q err=%v", code, err)
	}
	ApplyMeetingCompanionPatch(&saved, partial)
	view = MeetingCompanionProjection(saved)
	if !view.MeetingLiveExplainer || view.MeetingPrivateAskEnabled || view.MeetingPrivateAskMode != string(assistantwire.PrivateAskModeDirect) {
		t.Fatalf("partial projection mutated untouched fields: %+v", view)
	}

	// Invalid payloads fail with explicit error codes.
	cases := []struct {
		name                          string
		exp, expCtx, privOn, privMode string
		wantCode                      string
	}{
		{"null explainer", "null", "", "", "", CodeBadMeetingExplainer},
		{"string explainer", `"true"`, "", "", "", CodeBadMeetingExplainer},
		{"null context", "", "null", "", "", CodeBadMeetingExplainer},
		{"overlong context", "", `"` + strings.Repeat("x", MaxMeetingExplainerContextRunes+1) + `"`, "", "", CodeBadMeetingExplainer},
		{"null private enabled", "", "", "null", "", CodeBadMeetingPrivateAsk},
		{"int private enabled", "", "", "1", "", CodeBadMeetingPrivateAsk},
		{"invalid mode", "", "", "", `"auto"`, CodeBadMeetingPrivateAsk},
		{"empty mode", "", "", "", `""`, CodeBadMeetingPrivateAsk},
		{"null mode", "", "", "", "null", CodeBadMeetingPrivateAsk},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := func(s string) json.RawMessage {
				if s == "" {
					return nil
				}
				return json.RawMessage(s)
			}
			var tmp MeetingCompanionSettings
			gotCode, gotErr := DecodeMeetingCompanionPatch(&tmp, raw(tc.exp), raw(tc.expCtx), raw(tc.privOn), raw(tc.privMode))
			if gotCode != tc.wantCode || gotErr == nil {
				t.Fatalf("got (%q, %v), want code %q and error", gotCode, gotErr, tc.wantCode)
			}
		})
	}
}

func TestMeetingCompanionSettingsToolGetSet(t *testing.T) {
	ctx := context.Background()
	var state MeetingCompanionSettings
	read := func(context.Context) MeetingCompanionSettings { return state }
	save := func(_ context.Context, mutate func(*MeetingCompanionSettings)) error {
		mutate(&state)
		return nil
	}
	hasStore := func() bool { return true }

	if got, err := MeetingCompanionSettingGet(MeetingLiveExplainerKey, read)(ctx); err != nil || got != "false" {
		t.Fatalf("get explainer = (%q, %v), want (false, nil)", got, err)
	}
	if got, err := MeetingCompanionSettingGet(MeetingLiveExplainerContextKey, read)(ctx); err != nil || got != "(none)" {
		t.Fatalf("get context = (%q, %v), want ((none), nil)", got, err)
	}
	if got, err := MeetingCompanionSettingGet(MeetingPrivateAskEnabledKey, read)(ctx); err != nil || got != "true" {
		t.Fatalf("get private_ask_enabled = (%q, %v), want (true, nil)", got, err)
	}
	if got, err := MeetingCompanionSettingGet(MeetingPrivateAskModeKey, read)(ctx); err != nil || got != "direct" {
		t.Fatalf("get private_ask_mode = (%q, %v), want (direct, nil)", got, err)
	}

	// Unchanged value returns summary without cardText/apply.
	summary, card, apply, err := SetMeetingCompanionSetting(ctx, MeetingLiveExplainerKey, json.RawMessage(`false`), read, hasStore, save)
	if err != nil || card != nil || apply != nil || !strings.Contains(summary, "unchanged") {
		t.Fatalf("unchanged explainer = (%q, %v, %v, %v)", summary, card != nil, apply != nil, err)
	}

	// Flip explainer to true.
	_, card, apply, err = SetMeetingCompanionSetting(ctx, MeetingLiveExplainerKey, json.RawMessage(`true`), read, hasStore, save)
	if err != nil || card == nil || apply == nil {
		t.Fatalf("set explainer true failed: err=%v", err)
	}
	if text := card(i18n.En); !strings.Contains(text, "true") {
		t.Fatalf("explainer card text = %q", text)
	}
	if msg, err := apply(ctx); err != nil || !strings.Contains(msg, "true") {
		t.Fatalf("apply explainer = (%q, %v)", msg, err)
	}
	if !MeetingLiveExplainerOn(state) {
		t.Fatal("explainer was not saved as true")
	}

	// Set context & mode.
	_, card, apply, err = SetMeetingCompanionSetting(ctx, MeetingLiveExplainerContextKey, json.RawMessage(`"  Distributed systems  "`), read, hasStore, save)
	if err != nil || card == nil || apply == nil {
		t.Fatalf("set context failed: err=%v", err)
	}
	if _, err := apply(ctx); err != nil {
		t.Fatalf("apply context: %v", err)
	}
	if got, _ := MeetingCompanionSettingGet(MeetingLiveExplainerContextKey, read)(ctx); got != "Distributed systems" {
		t.Fatalf("saved context = %q", got)
	}

	_, card, apply, err = SetMeetingCompanionSetting(ctx, MeetingPrivateAskModeKey, json.RawMessage(`"main_chat"`), read, hasStore, save)
	if err != nil || card == nil || apply == nil {
		t.Fatalf("set mode failed: err=%v", err)
	}
	if _, err := apply(ctx); err != nil {
		t.Fatalf("apply mode: %v", err)
	}
	if got, _ := MeetingCompanionSettingGet(MeetingPrivateAskModeKey, read)(ctx); got != "main_chat" {
		t.Fatalf("saved mode = %q", got)
	}

	// Invalid values are rejected.
	if _, _, _, err := SetMeetingCompanionSetting(ctx, MeetingPrivateAskEnabledKey, json.RawMessage(`"yes"`), read, hasStore, save); err == nil {
		t.Fatal("expected error for string bool")
	}
	if _, _, _, err := SetMeetingCompanionSetting(ctx, MeetingPrivateAskModeKey, json.RawMessage(`"bogus"`), read, hasStore, save); err == nil {
		t.Fatal("expected error for bogus mode")
	}
}
