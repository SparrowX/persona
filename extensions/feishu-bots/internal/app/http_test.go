package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func newTestHTTPService(t *testing.T, feishuURL string) (*Service, http.Handler, context.Context) {
	t.Helper()
	dataDir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	svc := New("0.1.10", nil).WithFeishuClientFactory(func(appID, appSecret, domain string) *feishu.Client {
		return feishu.NewClient(appID, appSecret, domain).WithBaseURL(feishuURL)
	})
	prog := svc.Program()
	if prog.HTTP == nil {
		t.Fatal("Program().HTTP is nil; expected HTTP handler to be mounted")
	}
	if _, err := prog.Init(ctx, &ext.Init{
		InitializeParams: wire.InitializeParams{
			Extension: &wire.ExtensionInfo{ID: ExtensionID, Version: "0.1.10", DataDir: dataDir},
			Secrets:   map[string]string{store.SecretKeyName: testRegHexKey},
		},
	}, nil); err != nil {
		t.Fatalf("init failed: %v", err)
	}
	return svc, prog.HTTP, ctx
}

func TestHTTPMeetingsAutoJoinAuthAndValidation(t *testing.T) {
	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
	}))
	defer fakeFeishu.Close()

	_, h, _ := newTestHTTPService(t, fakeFeishu.URL)

	// 1. Non-POST methods must return 405 Method Not Allowed.
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(method, "/meetings/auto-join", nil)
		req.Header.Set("X-Persona-Role", "full")
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s /meetings/auto-join status = %d, want 405 (body=%s)", method, rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Allow"); got != http.MethodPost {
			t.Fatalf("Allow header = %q, want POST", got)
		}
	}

	// 2. X-Persona-Role authorization: missing, invalid, multi-value, or non-canonical duplicates must be 403.
	authCases := []struct {
		name    string
		headers http.Header
		want    int
	}{
		{"missing role", http.Header{}, http.StatusForbidden},
		{"empty role", http.Header{"X-Persona-Role": {""}}, http.StatusForbidden},
		{"answer role", http.Header{"X-Persona-Role": {"answer"}}, http.StatusForbidden},
		{"guest role", http.Header{"X-Persona-Role": {"guest"}}, http.StatusForbidden},
		{"duplicate full+answer", http.Header{"X-Persona-Role": {"full", "answer"}}, http.StatusForbidden},
		{"non-canonical duplicate", http.Header{"X-Persona-Role": {"full"}, "x-persona-role": {"extension"}}, http.StatusForbidden},
		{"comma joined", http.Header{"X-Persona-Role": {"full,extension"}}, http.StatusForbidden},
		{"full role allowed", http.Header{"X-Persona-Role": {"full"}}, http.StatusOK},
		{"extension role allowed", http.Header{"X-Persona-Role": {"extension"}}, http.StatusOK},
	}
	for _, tc := range authCases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/meetings/auto-join", strings.NewReader(`{"meeting_no":"258206453","topic":"Weekly Review"}`))
			for k, vals := range tc.headers {
				req.Header[k] = append([]string(nil), vals...)
			}
			h.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d (body=%s)", rec.Code, tc.want, rec.Body.String())
			}
		})
	}

	// 3. Request validation: unknown fields, invalid JSON, trailing tokens, bad meeting_no, overly long fields, >64 KiB body.
	validationCases := []struct {
		name     string
		body     string
		wantCode int
	}{
		{"unknown field", `{"meeting_no":"258206453","extra":true}`, http.StatusBadRequest},
		{"malformed json", `{"meeting_no":`, http.StatusBadRequest},
		{"trailing json", `{"meeting_no":"258206453"}{}`, http.StatusBadRequest},
		{"invalid meeting_no short", `{"meeting_no":"12345"}`, http.StatusBadRequest},
		{"empty meeting_no", `{"topic":"Only topic"}`, http.StatusBadRequest},
		{"topic too long", `{"meeting_no":"258206453","topic":"` + strings.Repeat("a", maxAutoJoinTopicRunes+1) + `"}`, http.StatusBadRequest},
		{"event_key too long", `{"meeting_no":"258206453","event_key":"` + strings.Repeat("k", maxAutoJoinEventKeyRunes+1) + `"}`, http.StatusBadRequest},
		{"bot_id too long", `{"meeting_no":"258206453","bot_id":"` + strings.Repeat("b", maxAutoJoinBotIDRunes+1) + `"}`, http.StatusBadRequest},
		{"password too long", `{"meeting_no":"258206453","password":"` + strings.Repeat("p", maxAutoJoinPasswordRunes+1) + `"}`, http.StatusBadRequest},
		{"control char in event_key", `{"meeting_no":"258206453","event_key":"ev\n1"}`, http.StatusBadRequest},
		{"oversized body > 64KiB", `{"meeting_no":"258206453","topic":"` + strings.Repeat("x", maxAutoJoinBodyBytes+100) + `"}`, http.StatusRequestEntityTooLarge},
	}
	for _, tc := range validationCases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/meetings/auto-join", bytes.NewBufferString(tc.body))
			req.Header.Set("X-Persona-Role", "extension")
			h.ServeHTTP(rec, req)
			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d (body=%s)", rec.Code, tc.wantCode, rec.Body.String())
			}
		})
	}
}

func TestHTTPMeetingsAutoJoinEndToEndNoSecretLeakAndConcurrency(t *testing.T) {
	var (
		joinCalls  atomic.Int32
		meetingSeq atomic.Int32
		failNext   atomic.Bool
	)

	fakeFeishu := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "tenant_access_token": "tok_http", "expire": 7200})
		case "/open-apis/vc/v1/bots/join":
			joinCalls.Add(1)
			if failNext.Load() {
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 121005, "msg": "meeting not ready"})
				return
			}
			time.Sleep(15 * time.Millisecond)
			seq := meetingSeq.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]string{"meeting_id": "mt_http_" + string(rune('0'+seq))},
			})
		case "/open-apis/vc/v1/bots/events":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"items": []any{}}})
		case "/open-apis/vc/v1/bots/leave":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0})
		}
	}))
	defer fakeFeishu.Close()

	svc, h, ctx := newTestHTTPService(t, fakeFeishu.URL)

	const (
		secretApp      = "sec_super_secret_app_token_xyz"
		secretCalUser  = "u_super_secret_calendar_user_token"
		secretCalRenew = "rt_super_secret_calendar_refresh_token"
	)

	if _, err := svc.store.UpsertBot(store.BotConfig{
		ID:        "alpha-bot",
		Name:      "Alpha Review Bot",
		Enabled:   true,
		AppID:     "cli_alpha",
		AppSecret: secretApp,
		Domain:    "feishu",
		Meeting: store.MeetingConfig{
			AutoJoin:             true,
			TitleKeywords:        []string{"架构评审", "Design Review"},
			ExcludeKeywords:      []string{"1v1"},
			CalendarUserToken:    secretCalUser,
			CalendarRefreshToken: secretCalRenew,
		},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.store.UpsertBot(store.BotConfig{
		ID:        "beta-bot",
		Name:      "Beta NoAuto Bot",
		Enabled:   true,
		AppID:     "cli_beta",
		AppSecret: "sec_beta_secret",
		Domain:    "feishu",
		Meeting: store.MeetingConfig{
			AutoJoin: false,
		},
	}); err != nil {
		t.Fatal(err)
	}

	post := func(role, body string) (int, string, autoJoinHTTPResponse) {
		t.Helper()
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/meetings/auto-join", strings.NewReader(body))
		req.Header.Set("X-Persona-Role", role)
		h.ServeHTTP(rec, req)
		raw := rec.Body.String()
		for _, secret := range []string{secretApp, secretCalUser, secretCalRenew, "sec_beta_secret"} {
			if strings.Contains(raw, secret) {
				t.Fatalf("HTTP response leaked secret %q: %s", secret, raw)
			}
		}
		var out autoJoinHTTPResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, raw, out
	}

	// 1. Targeted bot with auto_join=false -> 200 skipped.
	code, _, out := post("extension", `{"meeting_no":"258206453","topic":"架构评审","bot_id":"beta-bot","event_key":"ev-1"}`)
	if code != http.StatusOK || !out.OK || out.Joined || out.Status != "skipped" {
		t.Fatalf("expected skipped response, got code=%d out=%+v", code, out)
	}

	// 2. Excluded title -> 200 no_matching_bot.
	code, _, out = post("extension", `{"meeting_no":"258206453","topic":"架构评审 1v1","event_key":"ev-1"}`)
	if code != http.StatusOK || !out.OK || out.Joined || out.Status != "no_matching_bot" {
		t.Fatalf("expected no_matching_bot for excluded title, got code=%d out=%+v", code, out)
	}

	// 3. Feishu failure does not poison event_key.
	failNext.Store(true)
	code, _, out = post("full", `{"meeting_no":"258206453","topic":"架构评审","event_key":"ev-1"}`)
	if code != http.StatusOK || out.Joined || out.Status != "failed" {
		t.Fatalf("expected failed status on Feishu error, got code=%d out=%+v", code, out)
	}
	failNext.Store(false)

	// 4. Concurrent triggers with the same event_key: only one joins, zero races, no secrets leaked.
	joinCalls.Store(0)
	var wg sync.WaitGroup
	outs := make([]autoJoinHTTPResponse, 5)
	for i := range outs {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			c, _, resp := post("extension", `{"meeting_no":"https://vc.feishu.cn/j/258206453","topic":"架构评审","event_key":"ev-1"}`)
			if c != http.StatusOK || !resp.OK {
				t.Errorf("goroutine %d unexpected code=%d resp=%+v", idx, c, resp)
			}
			outs[idx] = resp
		}(i)
	}
	wg.Wait()

	joined := 0
	var joinedMeetingID string
	for _, r := range outs {
		if r.Joined {
			joined++
			joinedMeetingID = r.MeetingID
		}
	}
	if joined != 1 || joinCalls.Load() != 1 || joinedMeetingID == "" {
		t.Fatalf("expected exactly 1 join and 1 Feishu call, got joined=%d calls=%d outs=%+v", joined, joinCalls.Load(), outs)
	}

	// 5. Same meeting with a fresh event_key triggers single-bot arbitration -> already_joined.
	code, _, out = post("full", `{"meeting_no":"258206453","topic":"架构评审","event_key":"ev-2"}`)
	if code != http.StatusOK || !out.OK || out.Joined || out.Status != "already_joined" || out.BotID != "alpha-bot" || out.MeetingID != joinedMeetingID {
		t.Fatalf("expected already_joined for active meeting, got code=%d out=%+v", code, out)
	}

	_ = svc.meeting.Leave(ctx, "alpha-bot", joinedMeetingID)
	time.Sleep(50 * time.Millisecond)
}

func TestUIMeetingConfigHintWithoutCalendarAuth(t *testing.T) {
	svc, page, ctx := newTestUIService(t, "")
	if _, err := svc.store.UpsertBot(store.BotConfig{
		ID:        "auto-bot",
		Name:      "Auto Bot",
		Enabled:   true,
		AppID:     "cli_auto_1",
		AppSecret: "sec_auto_1",
		Domain:    "feishu",
		Meeting:   store.MeetingConfig{AutoJoin: true},
	}); err != nil {
		t.Fatal(err)
	}

	res, err := page.Action(ctx, &ext.UIRequest{
		UIParams: wire.UIParams{
			Contribution: ExtensionID,
			Action:       "select_tab",
			Values:       map[string]string{"tab": tabBot, "bot_id": "auto-bot"},
		},
	})
	if err != nil {
		t.Fatalf("select_tab failed: %v", err)
	}
	assertValidSplitView(t, res.View)

	hint := findComponentByKey(res.View, "mt-vc-launcher-hint-auto-bot")
	if hint == nil || !strings.Contains(hint.Text, "外部触发器") || !strings.Contains(hint.Text, "日历") {
		t.Fatalf("expected meeting config hint to explain external triggers and optional calendar, got %+v", hint)
	}
	calRow := findComponentByKey(res.View, "mt-cal-status-auto-bot")
	if calRow == nil || !strings.Contains(calRow.Subtitle, "外部触发器") {
		t.Fatalf("expected calendar status subtitle to clarify external triggers still work without calendar auth, got %+v", calRow)
	}
}
