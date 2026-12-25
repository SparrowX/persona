package apierr

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

func TestAgyChannelRequiredSignInChangedLocalizedAndActionable(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		refusal := &rpc.Error{
			Code:    proto.CodeAgyChannelRequired,
			Message: "The node must supply the session channel to resume this conversation",
			Data: json.RawMessage(`{
				"delivered":"none",
				"retryable":false,
				"reason":"sign_in_changed",
				"saved_auth_mode":"oauth",
				"current_auth_mode":"gemini-api-key",
				"migratable":true
			}`),
		}
		rec := httptest.NewRecorder()
		Call(WithMachine(langWriter{rec, lang}, "Studio"), OnMachine(refusal, "Studio"))
		if rec.Code != http.StatusConflict {
			t.Fatalf("%s status = %d, want 409", lang, rec.Code)
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("%s unmarshal: %v", lang, err)
		}
		text, _ := out["error"].(string)
		if text == "" || strings.HasPrefix(text, "apierr-apierr.") || strings.Contains(text, "The node must supply the session channel") {
			t.Fatalf("%s error = %q, want localized sign-in explanation", lang, text)
		}
		if !strings.Contains(text, "Studio") {
			t.Fatalf("%s error missing machine name Studio: %q", lang, text)
		}
		if out["code"] != proto.CodeAgyChannelRequired || out["delivered"] != "none" || out["retryable"] != false {
			t.Fatalf("%s body flags = %v", lang, out)
		}
		if out["action"] != "switch_sign_in" {
			t.Fatalf("%s action = %v, want switch_sign_in", lang, out["action"])
		}
		if out["saved_auth_mode"] != "oauth" || out["current_auth_mode"] != "gemini-api-key" || out["migratable"] != true {
			t.Fatalf("%s missing auth mode metadata: %v", lang, out)
		}
	}
}

func TestAgyChannelRequiredMissingHasNoSwitchAction(t *testing.T) {
	for _, tc := range []struct {
		name string
		data json.RawMessage
	}{
		{"channel_missing", json.RawMessage(`{"delivered":"none","retryable":false,"reason":"channel_missing"}`)},
		{"bare_legacy_nil_data", nil},
		{"bare_legacy_null_data", json.RawMessage(`null`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
				refusal := &rpc.Error{
					Code:    proto.CodeAgyChannelRequired,
					Message: "The node must supply the session channel to resume this conversation",
					Data:    tc.data,
				}
				rec := httptest.NewRecorder()
				Call(WithMachine(langWriter{rec, lang}, "Studio"), OnMachine(refusal, "Studio"))
				if rec.Code != http.StatusConflict {
					t.Fatalf("%s status = %d, want 409", lang, rec.Code)
				}
				var out map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
					t.Fatalf("%s unmarshal: %v", lang, err)
				}
				if out["delivered"] != "none" || out["retryable"] != false {
					t.Fatalf("%s bare refusal lost non-delivery flags: %v", lang, out)
				}
				if _, hasAction := out["action"]; hasAction {
					t.Fatalf("%s channel_missing must not advertise action: %v", lang, out)
				}
				text, _ := out["error"].(string)
				if text == "" || strings.HasPrefix(text, "apierr-apierr.") || strings.Contains(text, "The node must supply the session channel") {
					t.Fatalf("%s error = %q, want localized channel_missing explanation", lang, text)
				}
			}
		})
	}
}

func TestAgyChannelRequiredLocalizeErrorJSON(t *testing.T) {
	enBody := CallBodyFor(i18n.En, "Studio", OnMachine(&rpc.Error{
		Code:    proto.CodeAgyChannelRequired,
		Message: "raw",
		Data:    json.RawMessage(`{"delivered":"none","retryable":false,"reason":"sign_in_changed","saved_auth_mode":"gemini-api-key","current_auth_mode":"oauth","migratable":true}`),
	}, "Studio"))
	raw, err := json.Marshal(enBody)
	if err != nil {
		t.Fatal(err)
	}
	zhBytes := LocalizeErrorJSON(i18n.ZhHans, raw)
	var zhBody map[string]any
	if err := json.Unmarshal(zhBytes, &zhBody); err != nil {
		t.Fatal(err)
	}
	wantZh := Sentence(i18n.ZhHans, proto.CodeAgyChannelRequired, zhBody)
	if zhBody["error"] != wantZh || zhBody["action"] != "switch_sign_in" {
		t.Fatalf("LocalizeErrorJSON zh-Hans = %v, want error=%q action=switch_sign_in", zhBody, wantZh)
	}

	lb := LocalizedBody(http.StatusConflict, proto.CodeAgyChannelRequired, errors.New("raw"), i18n.En)
	if lb["delivered"] != "none" || lb["retryable"] != false {
		t.Fatalf("LocalizedBody flags = %v", lb)
	}
}

func TestRapidAgyChannelRequiredInvariants(t *testing.T) {
	langs := []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja}
	modes := []string{"", "oauth", "gemini-api-key", "other"}
	reasons := []string{"", "sign_in_changed", "channel_missing", "unknown"}
	rapid.Check(t, func(t *rapid.T) {
		lang := rapid.SampledFrom(langs).Draw(t, "lang")
		reason := rapid.SampledFrom(reasons).Draw(t, "reason")
		saved := rapid.SampledFrom(modes).Draw(t, "saved")
		current := rapid.SampledFrom(modes).Draw(t, "current")
		migratable := rapid.Bool().Draw(t, "migratable")
		machine := rapid.SampledFrom([]string{"", "Studio", "Laptop"}).Draw(t, "machine")

		data := map[string]any{
			"delivered": "none",
			"retryable": false,
		}
		if reason != "" {
			data["reason"] = reason
		}
		if saved != "" {
			data["saved_auth_mode"] = saved
		}
		if current != "" {
			data["current_auth_mode"] = current
		}
		if migratable {
			data["migratable"] = true
		}
		raw, _ := json.Marshal(data)
		refusal := &rpc.Error{Code: proto.CodeAgyChannelRequired, Message: "raw", Data: raw}
		if machine != "" {
			refusal = OnMachine(refusal, machine).(*rpc.Error)
		}
		body := CallBodyFor(lang, machine, refusal)
		if body["delivered"] != "none" || body["retryable"] != false {
			t.Fatalf("must always be definite non-delivery: %v", body)
		}
		text, _ := body["error"].(string)
		if text == "" || strings.HasPrefix(text, "apierr-apierr.") || strings.HasPrefix(text, "rpc-errors.") {
			t.Fatalf("unresolved or empty localized message: %q", text)
		}
		validPair := reason == "sign_in_changed" &&
			(saved == "oauth" || saved == "gemini-api-key") &&
			(current == "oauth" || current == "gemini-api-key") &&
			saved != current
		wantAction := ""
		if validPair && migratable {
			wantAction = "switch_sign_in"
		}
		gotAction, _ := body["action"].(string)
		if gotAction != wantAction {
			t.Fatalf("action = %q, want %q (reason=%q saved=%q current=%q migratable=%v)", gotAction, wantAction, reason, saved, current, migratable)
		}
	})
}
