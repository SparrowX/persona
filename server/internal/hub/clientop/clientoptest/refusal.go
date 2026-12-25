package clientoptest

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type DeliverRefusal func(t *testing.T, ctx context.Context, name string, reject func(context.Context) error) (int, []byte)

// A node's coded refusal of a send is explained in the request's language and names the machine (docs/assistant/onboarding.md
// 4.6 rule 2).
func CheckSendRefusalSaysWhyInTheRequestLanguage(t *testing.T, deliver DeliverRefusal) {
	reject := func(context.Context) error {
		return &rpc.Error{Code: proto.CodeClaudeMissing, Message: "zsh:1: command not found: claude",
			Data: json.RawMessage(`{"delivered":"none","launcher":"claude"}`)}
	}
	ctx := i18n.With(context.Background(), i18n.En)
	status, body := deliver(t, ctx, "Work Laptop", reject)
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("body %s: %v", body, err)
	}
	if status != 409 || out["code"] != proto.CodeClaudeMissing || out["machine_name"] != "Work Laptop" ||
		out["error"] != "Claude Code isn't installed on Work Laptop yet." || out["action"] != "install_claude" {
		t.Fatalf("refusal: %d %v", status, out)
	}
}

// CheckSendNotDeliveredRefusalLocalized checks the wording of a not_delivered refusal. specific is a node's own sentence
// with recovery instructions, which stays as it came for an English reader too. The catalog's sentences themselves are pinned by the
// i18n package's TestNotDeliveredMessages.
func CheckSendNotDeliveredRefusalLocalized(t *testing.T, deliver DeliverRefusal, specific string) {
	t.Run("generic terminal refusal localizes by reason", func(t *testing.T) {
		for _, tc := range []struct{ reason, wantKey string }{
			{"terminal_refused", "rpc-errors.not_delivered"},
			{"terminal_finished", "rpc-errors.not_delivered_finished"},
		} {
			for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
				t.Run(tc.reason+"/"+string(lang), func(t *testing.T) {
					reject := func(context.Context) error {
						return &rpc.Error{
							Code:    "not_delivered",
							Message: i18n.T(i18n.Default, "rpc-errors.not_delivered"),
							Data:    json.RawMessage(`{"delivered":"none","reason":"` + tc.reason + `"}`),
						}
					}
					ctx := i18n.With(context.Background(), lang)
					status, body := deliver(t, ctx, "", reject)
					var out map[string]any
					if err := json.Unmarshal(body, &out); err != nil {
						t.Fatalf("body %s: %v", body, err)
					}
					want := i18n.T(lang, tc.wantKey)
					if status != 409 || out["code"] != "not_delivered" || out["delivered"] != "none" || out["error"] != want {
						t.Fatalf("refusal(%s/%s) = %d %v, want 409 error=%q", tc.reason, lang, status, out, want)
					}
				})
			}
		}
	})

	t.Run("specific not_delivered recovery guidance is preserved", func(t *testing.T) {
		reject := func(context.Context) error {
			return &rpc.Error{
				Code:    "not_delivered",
				Message: specific,
				Data:    json.RawMessage(`{"delivered":"none"}`),
			}
		}
		ctx := i18n.With(context.Background(), i18n.En)
		status, body := deliver(t, ctx, "", reject)
		var out map[string]any
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatalf("body %s: %v", body, err)
		}
		if status != 409 || out["code"] != "not_delivered" || out["delivered"] != "none" || out["error"] != specific {
			t.Fatalf("specific refusal = %d %v, want preserved %q", status, out, specific)
		}
	})

	t.Run("partial settings refusals do not say nothing was typed", func(t *testing.T) {
		for _, tc := range []struct {
			name, code, reason, wantKey string
		}{
			{"terminal_refused", "not_delivered", "terminal_refused", "rpc-errors.modes_partial_not_delivered"},
			{"terminal_finished", "not_delivered", "terminal_finished", "rpc-errors.modes_partial_terminal_finished"},
			{"dialog_open", "dialog_open", "", "rpc-errors.modes_partial_dialog_open"},
		} {
			for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
				t.Run(tc.name+"/"+string(lang), func(t *testing.T) {
					const origDetail = "original refusal diagnostic"
					data := map[string]any{"delivered": "unknown", "partial": true, "detail": origDetail}
					if tc.reason != "" {
						data["reason"] = tc.reason
					}
					rawData, _ := json.Marshal(data)
					reject := func(context.Context) error {
						return &rpc.Error{Code: tc.code, Message: i18n.T(i18n.Default, tc.wantKey), Data: rawData}
					}
					ctx := i18n.With(context.Background(), lang)
					status, body := deliver(t, ctx, "", reject)
					var out map[string]any
					if err := json.Unmarshal(body, &out); err != nil {
						t.Fatalf("body %s: %v", body, err)
					}
					want := i18n.T(lang, tc.wantKey)
					if status != 409 || out["code"] != tc.code || out["delivered"] != "unknown" || out["error"] != want || out["detail"] != origDetail {
						t.Fatalf("partial(%s/%s) = %d %v, want 409 error=%q detail=%q", tc.name, lang, status, out, want, origDetail)
					}
				})
			}
		}
	})

	t.Run("delivery_unknown localizes to in_doubt with 502 and unknown delivery", func(t *testing.T) {
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			t.Run(string(lang), func(t *testing.T) {
				const detail = "guide retry blocked after first attempt"
				reject := func(context.Context) error {
					return &rpc.Error{
						Code:    "delivery_unknown",
						Message: detail,
						Data:    json.RawMessage(`{"delivered":"unknown"}`),
					}
				}
				ctx := i18n.With(context.Background(), lang)
				status, body := deliver(t, ctx, "", reject)
				var out map[string]any
				if err := json.Unmarshal(body, &out); err != nil {
					t.Fatalf("body %s: %v", body, err)
				}
				want := i18n.T(lang, "rpc-errors.in_doubt")
				if status != 502 || out["code"] != "delivery_unknown" || out["delivered"] != "unknown" || out["error"] != want || out["detail"] != detail {
					t.Fatalf("delivery_unknown(%s) = %d %v, want 502 error=%q detail=%q", lang, status, out, want, detail)
				}
			})
		}
	})

	t.Run("guide_retry_refused localizes structured fields in every language", func(t *testing.T) {
		for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			t.Run(string(lang), func(t *testing.T) {
				reject := func(context.Context) error {
					return &rpc.Error{
						Code:    "delivery_unknown",
						Message: i18n.T(i18n.Default, "rpc-errors.guide_retry_refused", i18n.Args{"dialog": "Teach auto mode", "retry_code": "dialog_open"}),
						Data:    json.RawMessage(`{"delivered":"unknown","reason":"guide_retry_refused","dialog":"Teach auto mode","retry_code":"dialog_open"}`),
					}
				}
				ctx := i18n.With(context.Background(), lang)
				status, body := deliver(t, ctx, "", reject)
				var out map[string]any
				if err := json.Unmarshal(body, &out); err != nil {
					t.Fatalf("body %s: %v", body, err)
				}
				want := i18n.T(lang, "rpc-errors.guide_retry_refused", i18n.Args{"dialog": "Teach auto mode", "retry_code": "dialog_open"})
				if status != 502 || out["code"] != "delivery_unknown" || out["delivered"] != "unknown" || out["error"] != want {
					t.Fatalf("guide_retry_refused(%s) = %d %v, want 502 error=%q", lang, status, out, want)
				}
			})
		}
	})
}
