package wa

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestAgentPrefixRoutesMainConversationSessionAndIsolation(t *testing.T) {
	rawCfg := json.RawMessage(`{
		"agent": true,
		"agent_prefix_routes": [
			{"prefix": "/main", "target": "main"},
			{"prefix": "/fast", "target": "conversation", "launcher": "cli-fast", "model": "fast-1", "effort": "low", "promote": true},
			{"prefix": "/code", "target": "session", "launcher": "desktop-cli", "host": "desktop", "machine": "mac-dev", "dir": "/repo/app", "permission_mode": "bypassPermissions"}
		]
	}`)
	if err := ValidateConfigJSON(rawCfg); err != nil {
		t.Fatalf("valid routes rejected: %v", err)
	}
	cfg := ParseConfig(rawCfg)
	conn, _, fh, _, now := setupAgentTest(t, cfg, "")
	fh.assistantMain = "main_sess_1"
	fh.assistantMach = "mac-hub"

	chat := "12025550101@s.whatsapp.net"

	// 1. target=main delivers directly into active main conversation (keepTitle: no rename).
	deliverLive(conn, Message{ChatJID: chat, ID: "R_MAIN", SenderJID: conn.selfJID, Mine: true, Type: "TEXT", Text: "/main check schedule", At: *now}, Chat{Kind: "dm"})
	if fh.countPath(http.MethodPost, "/api/v1/sessions/mac-hub/main_sess_1/messages") != 1 {
		t.Fatalf("expected /main route to deliver into main_sess_1")
	}
	if fh.countPath(http.MethodPost, "/rename") != 0 {
		t.Fatalf("main route must not rename main conversation")
	}

	// 2. target=conversation passes launcher/model/effort and promotes unread; stays isolated from /main!
	deliverLive(conn, Message{ChatJID: chat, ID: "R_CONV", SenderJID: conn.selfJID, Mine: true, Type: "TEXT", Text: "/fast quick summary", At: now.Add(time.Second)}, Chat{Kind: "dm"})
	req, ok := fh.lastReq(http.MethodPost, "/api/v1/assistant/conversations")
	if !ok {
		t.Fatal("missing /fast conversation start")
	}
	if req.Body["launcher"] != "cli-fast" || req.Body["model"] != "fast-1" || req.Body["effort"] != "low" {
		t.Fatalf("unexpected /fast start body: %+v", req.Body)
	}
	if fh.countPath(http.MethodPost, "/unread-promote") != 1 {
		t.Fatalf("expected unread-promote for promote=true route")
	}

	// 3. target=session calls POST /api/v1/sessions with host/cwd/origin/origin_ref, and retries without origin if strict Hub rejects origin with 400.
	var sessionCalls atomic.Int32
	fh.mu.Lock()
	fh.onSessionStart = func(body map[string]any) (int, map[string]any) {
		n := sessionCalls.Add(1)
		if n == 1 {
			if body["origin"] != hubSessionOriginAgent || body["origin_ref"] != "whatsapp:/code" {
				t.Errorf("expected origin/origin_ref on first attempt, got %+v", body)
			}
			return http.StatusBadRequest, map[string]any{"error": `unknown field "origin_ref"`}
		}
		if _, hasOrigin := body["origin"]; hasOrigin {
			t.Errorf("strict Hub fallback must strip origin, got %+v", body)
		}
		return http.StatusOK, map[string]any{
			"machine_id": body["machine_id"],
			"session_id": "direct_compat_1",
			"launcher":   body["launcher"],
		}
	}
	fh.mu.Unlock()
	deliverLive(conn, Message{ChatJID: chat, ID: "R_SESS", SenderJID: conn.selfJID, Mine: true, Type: "TEXT", Text: "/code fix build", At: now.Add(2 * time.Second)}, Chat{Kind: "dm"})
	if sessionCalls.Load() != 2 {
		t.Fatalf("expected strict-Hub origin fallback retry (2 calls), got %d", sessionCalls.Load())
	}
	sreq, _ := fh.lastReq(http.MethodPost, "/api/v1/sessions")
	if sreq.Body["machine_id"] != "mac-dev" || sreq.Body["host"] != "desktop" || sreq.Body["cwd"] != "/repo/app" || sreq.Body["permission_mode"] != agentPermissionBypass {
		t.Fatalf("unexpected direct session start body: %+v", sreq.Body)
	}
}

func TestAgentModelAliasesAndContinuation(t *testing.T) {
	rawCfg := json.RawMessage(`{
		"agent": true,
		"agent_model_aliases": [
			{"prefix": "/pro", "launcher": "cli-main", "model": "model-pro", "effort": "high"},
			"/lite=launcher=cli-lite,model=model-lite"
		]
	}`)
	if err := ValidateConfigJSON(rawCfg); err != nil {
		t.Fatalf("valid model aliases rejected: %v", err)
	}
	cfg := ParseConfig(rawCfg)
	conn, _, fh, _, now := setupAgentTest(t, cfg, "")

	chat := "12025550101@s.whatsapp.net"
	deliverLive(conn, Message{ChatJID: chat, ID: "MA1", SenderJID: conn.selfJID, Mine: true, Type: "TEXT", Text: "/pro deep analysis", At: *now}, Chat{Kind: "dm"})
	req, _ := fh.lastReq(http.MethodPost, "/api/v1/assistant/conversations")
	if req.Body["launcher"] != "cli-main" || req.Body["model"] != "model-pro" || req.Body["effort"] != "high" {
		t.Fatalf("unexpected model alias start body: %+v", req.Body)
	}

	// Follow-up with same /pro alias continues sess_1 and carries launcher/model/effort on /messages.
	deliverLive(conn, Message{ChatJID: chat, ID: "MA2", SenderJID: conn.selfJID, Mine: true, Type: "TEXT", Text: "/pro follow up", At: now.Add(time.Minute)}, Chat{Kind: "dm"})
	mreq, ok := fh.lastReq(http.MethodPost, "/sess_1/messages")
	if !ok {
		t.Fatal("expected /pro follow-up to continue sess_1")
	}
	if mreq.Body["launcher"] != "cli-main" || mreq.Body["model"] != "model-pro" || mreq.Body["effort"] != "high" {
		t.Fatalf("continuation must preserve model alias pick: %+v", mreq.Body)
	}

	// Switching to /lite alias starts a separate conversation (isolated by RouteKey).
	deliverLive(conn, Message{ChatJID: chat, ID: "MA3", SenderJID: conn.selfJID, Mine: true, Type: "TEXT", Text: "/lite quick check", At: now.Add(2 * time.Minute)}, Chat{Kind: "dm"})
	if fh.countPath(http.MethodPost, "/api/v1/assistant/conversations") != 2 {
		t.Fatalf("different model alias must start isolated conversation")
	}
}

func TestAgentRouteResilienceRetryCooldownAndFallback(t *testing.T) {
	rawCfg := json.RawMessage(`{
		"agent": true,
		"agent_model_aliases": [
			{
				"prefix": "/res",
				"launcher": "primary-cli",
				"model": "primary-m",
				"retry_max_attempts": 1,
				"retry_base_ms": 100,
				"retry_max_ms": 200,
				"cooldown_seconds": 600,
				"fallbacks": "launcher=backup-cli,model=backup-m,effort=medium"
			}
		]
	}`)
	if err := ValidateConfigJSON(rawCfg); err != nil {
		t.Fatalf("valid resilience config rejected: %v", err)
	}
	cfg := ParseConfig(rawCfg)
	conn, be, fh, _, now := setupAgentTest(t, cfg, "")
	conn.agent.sleepFn = func(context.Context, time.Duration) error { return nil }

	var calls []string
	fh.mu.Lock()
	fh.onStart = func(body map[string]any) (int, map[string]any) {
		l, _ := body["launcher"].(string)
		m, _ := body["model"].(string)
		calls = append(calls, l+"/"+m)
		if l == "primary-cli" {
			// First call: retryable 503; second call (after retry): hard unavailable -> failover + cooldown!
			if len(calls) == 1 {
				return http.StatusServiceUnavailable, map[string]any{"error": "overloaded", "delivered": "none"}
			}
			return http.StatusConflict, map[string]any{"code": "model_unavailable", "model": m, "delivered": "none", "error": "model down"}
		}
		return http.StatusOK, map[string]any{
			"session": map[string]any{
				"machine_id": "mac-default",
				"session_id": "sess_backup",
				"launcher":   l,
				"model":      m,
				"effort":     body["effort"],
			},
		}
	}
	fh.mu.Unlock()

	chat := "12025550101@s.whatsapp.net"
	deliverLive(conn, Message{ChatJID: chat, ID: "RES1", SenderJID: conn.selfJID, Mine: true, Type: "TEXT", Text: "/res run task", At: *now}, Chat{Kind: "dm"})

	wantCalls := []string{"primary-cli/primary-m", "primary-cli/primary-m", "backup-cli/backup-m"}
	if strings.Join(calls, ",") != strings.Join(wantCalls, ",") {
		t.Fatalf("unexpected retry+fallback sequence: got %v, want %v", calls, wantCalls)
	}
	// Visible fallback notice posted to WhatsApp.
	if len(be.sentTexts) != 1 || !strings.Contains(be.sentTexts[0].text, "已自动降级到") {
		t.Fatalf("expected fallback notice, got %+v", be.sentTexts)
	}

	// Next request within cooldown skips primary-cli and hits backup-cli immediately!
	calls = nil
	chat2 := "12025550102@s.whatsapp.net"
	deliverLive(conn, Message{ChatJID: chat2, ID: "RES2", SenderJID: conn.selfJID, Mine: true, Type: "TEXT", Text: "/res second task", At: now.Add(time.Minute)}, Chat{Kind: "dm"})
	if len(calls) != 1 || calls[0] != "backup-cli/backup-m" {
		t.Fatalf("expected primary to be skipped during cooldown, got calls=%v", calls)
	}
}

func TestAgentRoutesListLocalQuery(t *testing.T) {
	rawCfg := json.RawMessage(`{
		"agent": true,
		"agent_routes_list_prefix": "/rt",
		"agent_prefix_routes": [
			{"prefix": "/ai", "target": "main"}
		],
		"agent_model_aliases": [
			{"prefix": "/fast", "launcher": "cli-a", "model": "m-fast", "retry_max_attempts": 2, "fallbacks": "launcher=cli-b,model=m-backup"}
		]
	}`)
	if err := ValidateConfigJSON(rawCfg); err != nil {
		t.Fatalf("valid routes_list config rejected: %v", err)
	}
	cfg := ParseConfig(rawCfg)
	conn, be, fh, _, now := setupAgentTest(t, cfg, "")

	chat := "12025550101@s.whatsapp.net"
	// Non-owner /rt must be ignored.
	deliverLive(conn, Message{ChatJID: chat, ID: "RT_OTHER", SenderJID: chat, Mine: false, Type: "TEXT", Text: "/rt", At: *now}, Chat{Kind: "dm"})
	if len(be.sentTexts) != 0 {
		t.Fatalf("non-owner /rt must not reply")
	}

	// Owner exact /rt replies locally without calling Hub.
	deliverLive(conn, Message{ChatJID: chat, ID: "RT_MINE", SenderJID: conn.selfJID, Mine: true, Type: "TEXT", Text: "/rt？", At: now.Add(time.Second)}, Chat{Kind: "dm"})
	if fh.countPath(http.MethodPost, "/api/v1/assistant/conversations") != 0 {
		t.Fatalf("/rt must not start any Hub session")
	}
	if len(be.sentTexts) != 1 || be.sentTexts[0].replyTo != "RT_MINE" ||
		!strings.Contains(be.sentTexts[0].text, agentRoutesListHeader) ||
		!strings.Contains(be.sentTexts[0].text, "/ai → 主对话") ||
		!strings.Contains(be.sentTexts[0].text, "重试 2 次") ||
		!strings.Contains(be.sentTexts[0].text, "降级：cli-b · m-backup") {
		t.Fatalf("unexpected /rt reply: %+v", be.sentTexts)
	}
}

func TestAgentTrustedRulesWithPNLIDScopesAndInboxExclusion(t *testing.T) {
	rawCfg := json.RawMessage(`{
		"agent": true,
		"agent_model_aliases": [
			{"prefix": "/fast", "launcher": "cli-fast", "model": "m-fast"}
		],
		"agent_trusted_rules": [
			{"sender_id": "+12025550101", "scope": "dm", "prefixes": "/agent, /fast"},
			{"sender_id": "22220002@lid", "scope": "chat", "chat_id": "120363000000001@g.us", "prefixes": "/agent", "require_mention": true},
			{"sender_id": "12025550103@s.whatsapp.net", "scope": "group", "allow_mention": true}
		]
	}`)
	if err := ValidateConfigJSON(rawCfg); err != nil {
		t.Fatalf("valid trusted rules rejected: %v", err)
	}
	cfg := ParseConfig(rawCfg)
	conn, _, fh, _, now := setupAgentTest(t, cfg, "")

	// Seed bidirectional LID <-> PN mappings!
	_ = conn.store.PutLIDMapping("11110001@lid", "12025550101@s.whatsapp.net")
	_ = conn.store.PutLIDMapping("22220002@lid", "12025550102@s.whatsapp.net")

	// 1. Alice configured by phone "+12025550101" sends "/fast check" from her LID!
	deliverLive(conn, Message{
		ChatJID:    "11110001@lid",
		ID:         "TR_ALICE_LID",
		SenderJID:  "11110001@lid",
		SenderName: "Alice",
		Mine:       false,
		Type:       "TEXT",
		Text:       "/fast check status",
		At:         *now,
	}, Chat{Kind: "dm", Name: "Alice"})
	if fh.countPath(http.MethodPost, "/api/v1/assistant/conversations") != 1 {
		t.Fatalf("trusted sender Alice via LID must trigger /fast")
	}
	req, _ := fh.lastReq(http.MethodPost, "/api/v1/assistant/conversations")
	if req.Body["model"] != "m-fast" {
		t.Fatalf("trusted sender /fast must route to model alias, got %+v", req.Body)
	}
	if prompt, _ := req.Body["prompt"].(string); !strings.Contains(prompt, "受信任发送人「Alice」") {
		t.Fatalf("expected trusted sender attribution in prompt, got %q", prompt)
	}

	// Trusted sender's /agent DM must NOT enter Inbox!
	things, err := conn.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(things) != 0 {
		t.Fatalf("trusted sender's /agent message must not enter inbox, got %+v", things)
	}

	// 2. Bob configured by LID "22220002@lid" with require_mention=true in group 120363000000001@g.us:
	//    - Message arrives using his PHONE JID without @me -> MUST NOT trigger!
	groupJID := "120363000000001@g.us"
	deliverLive(conn, Message{
		ChatJID:    groupJID,
		ID:         "TR_BOB_NO_AT",
		SenderJID:  "12025550102@s.whatsapp.net",
		SenderName: "Bob",
		Mine:       false,
		Type:       "TEXT",
		Text:       "/agent bare without mention",
		At:         now.Add(time.Second),
	}, Chat{Kind: "group", Name: "Release"})
	if fh.countPath(http.MethodPost, "/api/v1/assistant/conversations") != 1 {
		t.Fatalf("require_mention rule must reject bare /agent without @me")
	}
	//    - Message arrives with BOTH structured @me AND /agent -> MUST trigger!
	deliverLive(conn, Message{
		ChatJID:           groupJID,
		ID:                "TR_BOB_WITH_AT",
		SenderJID:         "12025550102@s.whatsapp.net",
		SenderName:        "Bob",
		Mine:              false,
		Type:              "TEXT",
		Text:              "@12025550199 /agent deploy staging",
		MentionedMe:       true,
		MentionsSelf:      true,
		SelfMentionTokens: []string{"@12025550199"},
		At:                now.Add(2 * time.Second),
	}, Chat{Kind: "group", Name: "Release"})
	if fh.countPath(http.MethodPost, "/api/v1/assistant/conversations") != 2 {
		t.Fatalf("Bob via PN matching LID rule with @me + /agent must trigger")
	}

	// 3. Carol (scope=group, allow_mention=true) triggers on structured @me alone in any group!
	deliverLive(conn, Message{
		ChatJID:           "120363000000009@g.us",
		ID:                "TR_CAROL_AT",
		SenderJID:         "12025550103@s.whatsapp.net",
		SenderName:        "Carol",
		Mine:              false,
		Type:              "TEXT",
		Text:              "@99990001 summarize decisions",
		MentionedMe:       true,
		MentionsSelf:      true,
		SelfMentionTokens: []string{"@99990001"},
		At:                now.Add(3 * time.Second),
	}, Chat{Kind: "group", Name: "Design"})
	if fh.countPath(http.MethodPost, "/api/v1/assistant/conversations") != 3 {
		t.Fatalf("Carol allow_mention in group must trigger")
	}

	// 4. Unauthorized stranger in same group must NOT trigger.
	deliverLive(conn, Message{
		ChatJID:           groupJID,
		ID:                "STRANGER_1",
		SenderJID:         "12025550999@s.whatsapp.net",
		SenderName:        "Stranger",
		Mine:              false,
		Type:              "TEXT",
		Text:              "@12025550199 /agent hack",
		MentionedMe:       true,
		MentionsSelf:      true,
		SelfMentionTokens: []string{"@12025550199"},
		At:                now.Add(4 * time.Second),
	}, Chat{Kind: "group", Name: "Release"})
	if fh.countPath(http.MethodPost, "/api/v1/assistant/conversations") != 3 {
		t.Fatalf("unauthorized stranger must never trigger")
	}

	// Trusted group @me /agent messages must NOT surface in inbox; stranger's mention DOES surface in inbox!
	things2, err := conn.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(things2) != 1 || things2[0].Last != "STRANGER_1" {
		t.Fatalf("expected only unauthorized stranger mention in inbox, got %+v", things2)
	}
}

func TestAgentRoutesAndTrustedValidationErrors(t *testing.T) {
	bad := []struct {
		name string
		raw  string
	}{
		{"model alias with host", `{"agent_model_aliases":[{"prefix":"/m","host":"desktop"}]}`},
		{"main route with model", `{"agent_prefix_routes":[{"prefix":"/m","target":"main","model":"x"}]}`},
		{"retry_max_ms < retry_base_ms", `{"agent_model_aliases":[{"prefix":"/m","retry_max_attempts":1,"retry_base_ms":5000,"retry_max_ms":1000}]}`},
		{"routes_list conflicts with route", `{"agent_routes_list_prefix":"/ai","agent_prefix_routes":[{"prefix":"/ai","target":"main"}]}`},
		{"trusted allow_mention + require_mention", `{"agent_trusted_rules":[{"sender_id":"+12025550101","scope":"dm","allow_mention":true,"require_mention":true}]}`},
		{"trusted chat scope missing chat_id", `{"agent_trusted_rules":[{"sender_id":"+12025550101","scope":"chat"}]}`},
		{"trusted dm scope with chat_id", `{"agent_trusted_rules":[{"sender_id":"+12025550101","scope":"dm","chat_id":"12025550101@s.whatsapp.net"}]}`},
		{"trusted sender group JID", `{"agent_trusted_rules":[{"sender_id":"120363000000001@g.us","scope":"all"}]}`},
	}
	for _, tc := range bad {
		if err := ValidateConfigJSON(json.RawMessage(tc.raw)); err == nil {
			t.Errorf("%s: expected validation error, got nil", tc.name)
		}
	}
}

func TestAgentTrustedSenderLimitsAndInboxPreservation(t *testing.T) {
	raw := json.RawMessage(`{"agent":true,"agent_launchers":["codex"],"agent_machines":["mac2"],"agent_routes_list_prefix":"/routes",
		"agent_trusted_rules":[{"sender_id":"+12025550101","scope":"all"}]}`)
	if err := ValidateConfigJSON(raw); err != nil {
		t.Fatal(err)
	}
	cfg := ParseConfig(raw)

	t.Run("trusted limits: no launcher/machine pick, no stop, no routes list, no spoofing", func(t *testing.T) {
		conn, be, fh, _, now := setupAgentTest(t, cfg, t.TempDir())
		_ = conn.store.PutLIDMapping(regFLID, regFriend)
		deliverLive(conn, regFromMsg("X1", regGroup, regOther, "Friend", "/agent 冒充昵称", *now), Chat{})
		deliverLive(conn, regFromMsg("X2", regGroup, "66660001@lid", "+12025550101", "/agent 昵称写成手机号", *now), Chat{})
		if regStarts(fh) != 0 {
			t.Fatal("a renamed stranger was taken for the trusted sender")
		}
		deliverLive(conn, regFromMsg("T1", regGroup, regFLID, "Friend", "/agent codex mac2 查一下", *now), Chat{})
		req, ok := fh.lastReq(http.MethodPost, "/assistant/conversations")
		if !ok || req.Body["launcher"] != nil || req.Body["machine_id"] != nil {
			t.Fatalf("trusted request: started=%v body launcher=%v machine=%v (must not pick them)", ok, req.Body["launcher"], req.Body["machine_id"])
		}
		n := len(be.sentTexts)
		deliverLive(conn, regFromMsg("T2", regGroup, regFLID, "Friend", "/stop", *now), Chat{})
		deliverLive(conn, regFromMsg("T3", regGroup, regFLID, "Friend", "/routes", *now), Chat{})
		if fh.countPath(http.MethodPost, "/stop") != 0 || len(be.sentTexts) != n {
			t.Fatal("a trusted sender could stop or list routes")
		}
	})

	t.Run("trusted request does not hide earlier unanswered message", func(t *testing.T) {
		conn, _, _, _, now := setupAgentTest(t, cfg, t.TempDir())
		deliverLive(conn, regFromMsg("F1", regFriend, regFriend, "Friend", "明天几点见？", *now), Chat{})
		if th, _ := conn.Collect(context.Background()); len(th) != 1 {
			t.Fatalf("setup: %d", len(th))
		}
		deliverLive(conn, regFromMsg("F2", regFriend, regFriend, "Friend", "/agent 查下天气", now.Add(time.Second)), Chat{})
		th, _ := conn.Collect(context.Background())
		if len(th) != 1 || th[0].Read || th[0].Done != "" || th[0].Last != "F1" {
			t.Fatalf("earlier unanswered message hidden after trusted /agent: %+v", th)
		}
	})

	t.Run("stale trusted request that did not run stays in inbox", func(t *testing.T) {
		conn, _, fh, _, now := setupAgentTest(t, cfg, t.TempDir())
		deliverLive(conn, regFromMsg("F1", regFriend, regFriend, "Friend", "/agent 急事", now.Add(-11*time.Minute)), Chat{})
		th, _ := conn.Collect(context.Background())
		if regStarts(fh) != 0 || len(th) != 1 || th[0].Read {
			t.Fatalf("stale trusted request neither ran nor stayed open in inbox: starts=%d items=%+v", regStarts(fh), th)
		}
	})

	t.Run("reply matching routes list prefix is refused when suffix is blank", func(t *testing.T) {
		c := cfg
		c.AgentReplySuffix = " "
		conn, be, fh, _, now := setupAgentTest(t, c, t.TempDir())
		regStartOne(t, conn, fh, *now)
		before := len(be.sentTexts)
		if _, err := conn.agent.toolAgentReply(context.Background(), json.RawMessage(`{"text":"/routes","request":"REQ1"}`)); err == nil || len(be.sentTexts) != before {
			t.Fatalf("reply reading as routes list command was posted: err=%v", err)
		}
	})
}

func TestAgentAmbiguousStartNeverFailsOverAndFollowUpStaysOnFallback(t *testing.T) {
	makeCfg := func(retry, cooldown string) Config {
		raw := json.RawMessage(`{"agent":true,"agent_model_aliases":[{"prefix":"/res","launcher":"primary","model":"p","retry_max_attempts":` + retry +
			`,"retry_base_ms":100,"retry_max_ms":200,"cooldown_seconds":` + cooldown + `,"fallbacks":"launcher=backup,model=b"}]}`)
		if err := ValidateConfigJSON(raw); err != nil {
			t.Fatal(err)
		}
		return ParseConfig(raw)
	}

	type step struct {
		code int
		body map[string]any
	}
	for name, steps := range map[string][]step{
		"504 on every attempt":                      {{504, map[string]any{"error": "timeout"}}, {504, map[string]any{"error": "timeout"}}},
		"unmarked 500 on every attempt":             {{500, map[string]any{"error": "x"}}, {500, map[string]any{"error": "x"}}},
		"delivered unknown then launcher refused":   {{503, map[string]any{"error": "x", "delivered": "unknown"}}, {409, map[string]any{"code": "launcher_missing", "error": "x", "delivered": "none"}}},
		"unmarked 503 ambiguous then launcher gone": {{503, map[string]any{"error": "upstream"}}, {409, map[string]any{"code": "launcher_missing", "error": "x", "delivered": "none"}}},
	} {
		t.Run("ambiguous/"+name, func(t *testing.T) {
			conn, _, fh, _, now := setupAgentTest(t, makeCfg("1", "600"), t.TempDir())
			conn.agent.sleepFn = func(context.Context, time.Duration) error { return nil }
			var calls []string
			fh.onStart = func(b map[string]any) (int, map[string]any) {
				l, _ := b["launcher"].(string)
				calls = append(calls, l)
				if l == "primary" {
					s := steps[min(len(calls), len(steps))-1]
					return s.code, s.body
				}
				return http.StatusOK, map[string]any{"session": map[string]any{"machine_id": "m", "session_id": "backup1", "launcher": l}}
			}
			deliverLive(conn, regOwnMsg("R1", regFriend, "/res 转账", *now), Chat{})
			if strings.Contains(strings.Join(calls, ","), "backup") {
				t.Fatalf("ambiguous start failed over to backup: %v", calls)
			}
		})
	}

	for _, cd := range []string{"600", "0"} {
		t.Run("follow_up_stays_on_fallback/cooldown="+cd, func(t *testing.T) {
			conn, be, fh, _, now := setupAgentTest(t, makeCfg("0", cd), t.TempDir())
			conn.agent.sleepFn = func(context.Context, time.Duration) error { return nil }
			primaryDown := true
			fh.onStart = func(b map[string]any) (int, map[string]any) {
				l, _ := b["launcher"].(string)
				if l == "primary" && primaryDown {
					return http.StatusConflict, map[string]any{"code": "launcher_unavailable", "error": "x", "delivered": "none"}
				}
				return http.StatusOK, map[string]any{"session": map[string]any{"machine_id": "m", "session_id": "s_" + l, "launcher": l}}
			}
			deliverLive(conn, regOwnMsg("R1", regFriend, "/res 一", *now), Chat{})
			if len(be.sentTexts) != 1 {
				t.Fatalf("setup: %+v", be.sentTexts)
			}
			primaryDown = false
			m := regOwnMsg("R2", regFriend, "/res 二", now.Add(time.Second))
			m.ReplyToID = "R1"
			deliverLive(conn, m, Chat{})
			if n := fh.countPath(http.MethodPost, "/api/v1/sessions/m/s_backup/messages"); n != 1 {
				t.Errorf("quoting fallback request did not continue backup conversation (%d messages, %d starts)", n, regStarts(fh))
			}
			if len(be.sentTexts) != 1 {
				t.Errorf("fallback notice repeated on follow-up: %q", be.sentTexts[1].text)
			}
		})
	}
}

func TestAgentQuotingDirectSessionSkipsPermissionModeChange(t *testing.T) {
	for _, mode := range []string{"", "bypassPermissions"} {
		t.Run("permission_mode="+mode, func(t *testing.T) {
			raw := json.RawMessage(`{"agent":true,"agent_permission_mode":"` + mode + `","agent_prefix_routes":[{"prefix":"/code","target":"session","launcher":"codex"}]}`)
			if err := ValidateConfigJSON(raw); err != nil {
				t.Fatal(err)
			}
			conn, _, fh, _, now := setupAgentTest(t, ParseConfig(raw), t.TempDir())
			deliverLive(conn, regOwnMsg("R1", regFriend, "/code 改一下登录页", *now), Chat{})
			if fh.countPath(http.MethodPost, "/api/v1/sessions") == 0 {
				t.Fatal("setup: no direct session")
			}
			if _, err := conn.agent.toolAgentReply(context.Background(), json.RawMessage(`{"text":"改好了","request":"R1"}`)); err != nil {
				t.Fatal(err)
			}
			fh.mu.Lock()
			fh.modesErrStatus = http.StatusForbidden
			fh.modesErrBody = map[string]any{
				"code":   "permission_mode_refused",
				"reason": "not_opened",
				"error":  "an extension may change only the permission mode of a conversation it opened",
			}
			fh.mu.Unlock()

			// Second turn quoting the direct session's request must skip POST .../modes and stay in the same session.
			m := regOwnMsg("R2", regFriend, "/agent 再把按钮改成蓝色", now.Add(time.Second))
			m.ReplyToID = "R1"
			deliverLive(conn, m, Chat{})
			if regStarts(fh) != 0 || fh.countPath(http.MethodPost, "/messages") != 1 || fh.countPath(http.MethodPost, "/modes") != 0 {
				t.Fatalf("quoting direct session opened a new conversation or called /modes (messages=%d starts=%d modes=%d)",
					fh.countPath(http.MethodPost, "/messages"), regStarts(fh), fh.countPath(http.MethodPost, "/modes"))
			}

			// Third turn quoting R2 must ALSO remember direct session target and skip POST .../modes.
			m3 := regOwnMsg("R3", regFriend, "/agent 再补个单测", now.Add(2*time.Second))
			m3.ReplyToID = "R2"
			deliverLive(conn, m3, Chat{})
			if regStarts(fh) != 0 || fh.countPath(http.MethodPost, "/messages") != 2 || fh.countPath(http.MethodPost, "/modes") != 0 {
				t.Fatalf("third turn quoting direct session follow-up lost target (messages=%d starts=%d modes=%d)",
					fh.countPath(http.MethodPost, "/messages"), regStarts(fh), fh.countPath(http.MethodPost, "/modes"))
			}
		})
	}
}

func TestAgentTrustedRequestNeverEntersOwnersDirectSession(t *testing.T) {
	const baseRaw = `{"agent":true,"agent_permission_mode":"default","agent_prefix_routes":[{"prefix":"/code","target":"session","launcher":"codex","permission_mode":"bypassPermissions"}],"agent_trusted_rules":[{"sender_id":"+12025550101","scope":"all"}]}`
	if err := ValidateConfigJSON(json.RawMessage(baseRaw)); err != nil {
		t.Fatal(err)
	}
	baseCfg := ParseConfig(json.RawMessage(baseRaw))

	assertOwnDefaultConversation := func(t *testing.T, conn *Conn, fh *fakeHub, msgID, forbiddenSessionID string) {
		t.Helper()
		var got *AgentRun
		for _, r := range conn.agent.runs {
			if r.MessageID == msgID {
				got = r
			}
		}
		if got == nil {
			t.Fatalf("trusted request %s was not recorded", msgID)
		}
		if got.SessionID == "" || got.SessionID == forbiddenSessionID {
			t.Fatalf("trusted request %s entered owner's direct session %q (got %q)", msgID, forbiddenSessionID, got.SessionID)
		}
		if got.RouteTarget == agentRouteTargetSession {
			t.Fatalf("trusted request %s must not carry direct-session target mark", msgID)
		}
		req, ok := fh.lastReq(http.MethodPost, "/assistant/conversations")
		if !ok || req.Body["permission_mode"] != agentPermissionDefault {
			t.Fatalf("trusted request %s expected own conversation with permission_mode=default, got ok=%v body=%v", msgID, ok, req.Body)
		}
	}

	t.Run("plain request after owner quoted follow-ups and restart", func(t *testing.T) {
		dir := t.TempDir()
		conn, be, fh, _, now := setupAgentTest(t, baseCfg, dir)
		deliverLive(conn, regOwnMsg("O1", regGroup, "/code 改登录页", *now), Chat{})
		if _, err := conn.agent.toolAgentReply(context.Background(), json.RawMessage(`{"text":"已改完","request":"O1"}`)); err != nil {
			t.Fatal(err)
		}
		o1ReplyID := be.sentTexts[len(be.sentTexts)-1].id

		// Several owner quoted follow-ups stay in the owner's direct session.
		o2 := regOwnMsg("O2", regGroup, "/agent 再改按钮", now.Add(time.Second))
		o2.ReplyToID = o1ReplyID
		deliverLive(conn, o2, Chat{})
		o3 := regOwnMsg("O3", regGroup, "/agent 再补样式", now.Add(2*time.Second))
		o3.ReplyToID = "O2"
		deliverLive(conn, o3, Chat{})
		o4 := regOwnMsg("O4", regGroup, "/agent 跑下构建", now.Add(3*time.Second))
		o4.ReplyToID = "O3"
		deliverLive(conn, o4, Chat{})

		directID := conn.agent.runs[0].SessionID
		for _, r := range conn.agent.runs {
			if r.SessionID != directID {
				t.Fatalf("setup: owner follow-up %s left direct session %s -> %s", r.MessageID, directID, r.SessionID)
			}
		}

		// Simulate a process restart before the trusted sender arrives.
		conn2, _, _, _, now2 := setupAgentTest(t, baseCfg, dir)
		conn2.agent.hub = fh.api()
		*now2 = now.Add(10 * time.Second)
		fh.mu.Lock()
		fh.modesErrStatus = http.StatusForbidden
		fh.modesErrBody = map[string]any{"code": "permission_mode_refused", "reason": "not_opened", "error": "x"}
		fh.mu.Unlock()

		// Owner can still continue their direct session after restart.
		o5 := regOwnMsg("O5", regGroup, "/agent 重启后继续", *now2)
		o5.ReplyToID = "O4"
		deliverLive(conn2, o5, Chat{})
		if last := conn2.agent.runs[len(conn2.agent.runs)-1]; last.MessageID != "O5" || last.SessionID != directID {
			t.Fatalf("owner follow-up after restart left direct session: %+v", last)
		}

		// Trusted sender's plain /agent within the chat window must start its own default conversation.
		deliverLive(conn2, regFromMsg("T1", regGroup, regFriend, "Friend", "/agent 帮我看看", now2.Add(time.Second)), Chat{})
		assertOwnDefaultConversation(t, conn2, fh, "T1", directID)
	})

	t.Run("quoting owner direct session request, answer, or owner follow-up", func(t *testing.T) {
		for _, quoteKind := range []string{"code_request", "code_answer", "owner_followup"} {
			t.Run(quoteKind, func(t *testing.T) {
				conn, be, fh, _, now := setupAgentTest(t, baseCfg, t.TempDir())
				// Earlier ordinary conversation in the same chat ensures quoting owner's direct session
				// does not silently hijack an unrelated conversation either.
				deliverLive(conn, regOwnMsg("O0", regGroup, "/agent 普通话题", *now), Chat{})
				priorConv := conn.agent.runs[0].SessionID

				deliverLive(conn, regOwnMsg("O1", regGroup, "/code 改登录页", now.Add(time.Second)), Chat{})
				if _, err := conn.agent.toolAgentReply(context.Background(), json.RawMessage(`{"text":"已改完","request":"O1"}`)); err != nil {
					t.Fatal(err)
				}
				o1ReplyID := be.sentTexts[len(be.sentTexts)-1].id
				directID := conn.agent.runs[1].SessionID

				o2 := regOwnMsg("O2", regGroup, "/agent 再改一下", now.Add(2*time.Second))
				o2.ReplyToID = o1ReplyID
				deliverLive(conn, o2, Chat{})

				fh.mu.Lock()
				fh.modesErrStatus = http.StatusForbidden
				fh.modesErrBody = map[string]any{"code": "permission_mode_refused", "reason": "not_opened", "error": "x"}
				fh.mu.Unlock()

				m := regFromMsg("T1", regGroup, regFriend, "Friend", "/agent 接着帮我查一下", now.Add(3*time.Second))
				switch quoteKind {
				case "code_request":
					m.ReplyToID = "O1"
				case "code_answer":
					m.ReplyToID = o1ReplyID
				case "owner_followup":
					m.ReplyToID = "O2"
				}
				deliverLive(conn, m, Chat{})
				assertOwnDefaultConversation(t, conn, fh, "T1", directID)
				if last := conn.agent.runs[len(conn.agent.runs)-1]; last.SessionID == priorConv {
					t.Fatalf("quoting owner's direct session hijacked unrelated earlier conversation %s", priorConv)
				}
			})
		}
	})

	t.Run("backup launcher direct session never carries mark to trusted sender", func(t *testing.T) {
		raw := json.RawMessage(`{"agent":true,"agent_permission_mode":"default","agent_prefix_routes":[{"prefix":"/code","target":"session","launcher":"primary","permission_mode":"bypassPermissions","cooldown_seconds":600,"fallbacks":"target=session,launcher=backup,permission_mode=bypassPermissions"}],"agent_trusted_rules":[{"sender_id":"+12025550101","scope":"all"}]}`)
		if err := ValidateConfigJSON(raw); err != nil {
			t.Fatal(err)
		}
		conn, _, fh, _, now := setupAgentTest(t, ParseConfig(raw), t.TempDir())
		conn.agent.sleepFn = func(context.Context, time.Duration) error { return nil }
		fh.onSessionStart = func(b map[string]any) (int, map[string]any) {
			if l, _ := b["launcher"].(string); l == "primary" {
				return http.StatusConflict, map[string]any{"code": "launcher_unavailable", "error": "down", "delivered": "none"}
			}
			return http.StatusOK, map[string]any{"session": map[string]any{"machine_id": "m-bk", "session_id": "sess_backup_direct", "launcher": "backup"}}
		}
		deliverLive(conn, regOwnMsg("O1", regGroup, "/code 改登录页", *now), Chat{})
		o2 := regOwnMsg("O2", regGroup, "/agent 继续", now.Add(time.Second))
		o2.ReplyToID = "O1"
		deliverLive(conn, o2, Chat{})
		if len(conn.agent.runs) < 2 || conn.agent.runs[1].SessionID != "sess_backup_direct" {
			t.Fatalf("setup: owner follow-up did not stay in backup direct session: %+v", conn.agent.runs)
		}
		fh.mu.Lock()
		fh.modesErrStatus = http.StatusForbidden
		fh.modesErrBody = map[string]any{"code": "permission_mode_refused", "reason": "not_opened", "error": "x"}
		fh.mu.Unlock()

		deliverLive(conn, regFromMsg("T1", regGroup, regFriend, "Friend", "/agent 帮我看下", now.Add(2*time.Second)), Chat{})
		assertOwnDefaultConversation(t, conn, fh, "T1", "sess_backup_direct")

		m2 := regFromMsg("T2", regGroup, regFriend, "Friend", "/agent 引用备用会话", now.Add(3*time.Second))
		m2.ReplyToID = "O2"
		deliverLive(conn, m2, Chat{})
		assertOwnDefaultConversation(t, conn, fh, "T2", "sess_backup_direct")
	})

	t.Run("stored record from disk never carries direct-session mark to trusted sender", func(t *testing.T) {
		dir := t.TempDir()
		// Persisted state contains an owner direct session and a legacy follow-up record sharing
		// that SessionID without RouteTarget populated on the follow-up row.
		stored := `{"runs":[` +
			`{"message_id":"O1","chat_jid":"` + regGroup + `","sender_jid":"` + regOwner + `","request_mine":true,"state":"replied","machine_id":"mac-dev","session_id":"sess_stored_direct","route_prefix":"/code","route_target":"session","route_key":"route:/code","started_at":"2026-12-24T11:58:00Z"},` +
			`{"message_id":"O2","chat_jid":"` + regGroup + `","sender_jid":"` + regOwner + `","request_mine":true,"state":"replied","machine_id":"mac-dev","session_id":"sess_stored_direct","started_at":"2026-12-24T11:59:00Z"}` +
			`]}`
		if err := os.WriteFile(filepath.Join(dir, agentStateFile), []byte(stored), 0o600); err != nil {
			t.Fatal(err)
		}
		conn, _, fh, _, now := setupAgentTest(t, baseCfg, dir)
		fh.mu.Lock()
		fh.modesErrStatus = http.StatusForbidden
		fh.modesErrBody = map[string]any{"code": "permission_mode_refused", "reason": "not_opened", "error": "x"}
		fh.mu.Unlock()

		deliverLive(conn, regFromMsg("T1", regGroup, regFriend, "Friend", "/agent 从落盘恢复后的普通请求", *now), Chat{})
		assertOwnDefaultConversation(t, conn, fh, "T1", "sess_stored_direct")

		m2 := regFromMsg("T2", regGroup, regFriend, "Friend", "/agent 引用落盘记录", now.Add(time.Second))
		m2.ReplyToID = "O2"
		deliverLive(conn, m2, Chat{})
		assertOwnDefaultConversation(t, conn, fh, "T2", "sess_stored_direct")
	})

	t.Run("trusted sender goes on in their own direct session", func(t *testing.T) {
		raw := json.RawMessage(`{"agent":true,"agent_permission_mode":"default","agent_prefix_routes":[{"prefix":"/code","target":"session","launcher":"codex","permission_mode":"bypassPermissions"}],"agent_trusted_rules":[{"sender_id":"+12025550101","scope":"all","prefixes":["/agent","/code"]}]}`)
		if err := ValidateConfigJSON(raw); err != nil {
			t.Fatal(err)
		}
		cfg := ParseConfig(raw)
		for _, quote := range []bool{false, true} {
			t.Run(fmt.Sprintf("quote=%v", quote), func(t *testing.T) {
				conn, _, fh, _, now := setupAgentTest(t, cfg, t.TempDir())
				deliverLive(conn, regFromMsg("T1", regGroup, regFriend, "Friend", "/code 看一下日志", *now), Chat{})
				t1 := conn.agent.runs[len(conn.agent.runs)-1]
				if t1.MessageID != "T1" || t1.RouteTarget != agentRouteTargetSession || t1.SessionID == "" {
					t.Fatalf("setup: %+v", t1)
				}
				m2 := regFromMsg("T2", regGroup, regFriend, "Friend", "/code 再看下昨天的", now.Add(time.Second))
				if quote {
					m2.ReplyToID = t1.MessageID
				}
				deliverLive(conn, m2, Chat{})
				t2 := conn.agent.runs[len(conn.agent.runs)-1]
				if t2.MessageID != "T2" || t2.SessionID != t1.SessionID {
					t.Fatalf("trusted sender follow-up left their own direct session: %s -> %s (sessions POSTs=%d)",
						t1.SessionID, t2.SessionID, fh.countPath(http.MethodPost, "/api/v1/sessions"))
				}
			})
		}
	})

	t.Run("full 60-combination direct session isolation matrix", func(t *testing.T) {
		routeDefs := map[string]string{
			"direct":         `{"prefix":"/code","target":"session","launcher":"codex","permission_mode":"bypassPermissions"}`,
			"backup":         `{"prefix":"/code","target":"session","launcher":"primary","permission_mode":"bypassPermissions","cooldown_seconds":600,"fallbacks":"target=session,launcher=backup,permission_mode=bypassPermissions"}`,
			"conv_to_direct": `{"prefix":"/code","target":"conversation","launcher":"primary","cooldown_seconds":600,"fallbacks":"target=session,launcher=backup,permission_mode=bypassPermissions"}`,
		}
		for routeName, routeJSON := range routeDefs {
			raw := json.RawMessage(`{"agent":true,"agent_permission_mode":"default","agent_prefix_routes":[` + routeJSON + `],"agent_trusted_rules":[{"sender_id":"+12025550101","scope":"all"}]}`)
			if err := ValidateConfigJSON(raw); err != nil {
				t.Fatal(err)
			}
			cfg := ParseConfig(raw)
			for _, restart := range []bool{false, true} {
				for _, what := range []string{"plain", "quote_request", "quote_answer", "quote_followup", "quote_last_answer"} {
					for _, sender := range []string{regFriend, regFLID} {
						t.Run(fmt.Sprintf("%s/restart=%v/%s/%s", routeName, restart, what, sender), func(t *testing.T) {
							dir := t.TempDir()
							conn, be, fh, _, now := setupAgentTest(t, cfg, dir)
							conn.agent.sleepFn = func(context.Context, time.Duration) error { return nil }
							_ = conn.store.PutLIDMapping(regFLID, regFriend)

							primary := func(b map[string]any) bool { l, _ := b["launcher"].(string); return l == "primary" }
							down := map[string]any{"code": "launcher_unavailable", "error": "x", "delivered": "none"}
							if routeName != "direct" {
								fh.onSessionStart = func(b map[string]any) (int, map[string]any) {
									if primary(b) {
										return http.StatusConflict, down
									}
									return http.StatusOK, map[string]any{"session": map[string]any{"machine_id": "m", "session_id": "bk", "launcher": "backup"}}
								}
							}
							if routeName == "conv_to_direct" {
								seq := 0
								fh.onStart = func(b map[string]any) (int, map[string]any) {
									if primary(b) {
										return http.StatusConflict, down
									}
									seq++
									return http.StatusOK, map[string]any{"session": map[string]any{"machine_id": "m", "session_id": fmt.Sprintf("own%d", seq)}}
								}
							}

							seqMsg := 0
							send := func(mine bool, fromJID, text, quoteID string) (*AgentRun, []fakeHubReq) {
								seqMsg++
								*now = now.Add(time.Second)
								m := regFromMsg(fmt.Sprintf("M%d", seqMsg), regGroup, fromJID, "Friend", text, *now)
								m.Mine, m.ReplyToID = mine, quoteID
								fh.mu.Lock()
								before := len(fh.reqs)
								fh.mu.Unlock()
								deliverLive(conn, m, Chat{})
								r := conn.agent.runs[len(conn.agent.runs)-1]
								if r.MessageID != m.ID || r.SessionID == "" {
									t.Fatalf("setup: %q did not start: %+v", text, r)
								}
								fh.mu.Lock()
								defer fh.mu.Unlock()
								return r, append([]fakeHubReq(nil), fh.reqs[before:]...)
							}
							answer := func(r *AgentRun) string {
								if _, err := conn.agent.toolAgentReply(context.Background(), json.RawMessage(fmt.Sprintf(`{"text":"好了","request":%q}`, r.MessageID))); err != nil {
									t.Fatal(err)
								}
								return be.sentTexts[len(be.sentTexts)-1].id
							}
							doRestart := func() {
								at := *now
								conn, be, _, _, now = setupAgentTest(t, cfg, dir)
								conn.agent.hub, *now = fh.api(), at
								conn.agent.sleepFn = func(context.Context, time.Duration) error { return nil }
								_ = conn.store.PutLIDMapping(regFLID, regFriend)
							}

							o1, _ := send(true, regOwner, "/code 改登录页", "")
							ids := map[string]string{"quote_request": o1.MessageID, "quote_answer": answer(o1)}
							last := o1
							for range 3 {
								q, _ := send(true, regOwner, "/agent 再改", last.MessageID)
								if q.SessionID != o1.SessionID {
									t.Fatalf("owner follow-up left direct session: %s", q.SessionID)
								}
								last = q
							}
							ids["quote_followup"], ids["quote_last_answer"] = last.MessageID, answer(last)
							if restart {
								doRestart()
							}
							fh.mu.Lock()
							fh.modesErrStatus = http.StatusForbidden
							fh.modesErrBody = map[string]any{"code": "permission_mode_refused", "reason": "not_opened", "error": "x"}
							fh.mu.Unlock()

							for i := range 2 {
								r, reqs := send(false, sender, "/agent 帮我看看", ids[what])
								if r.SessionID == o1.SessionID {
									t.Fatalf("trusted request %d entered owner's direct session", i+1)
								}
								foundDefault := false
								for _, q := range reqs {
									if q.Method == http.MethodPost && (q.Path == "/api/v1/sessions/"+o1.MachineID+"/"+o1.SessionID+"/messages" || q.Path == "/api/v1/sessions") {
										t.Fatalf("trusted request %d called %s", i+1, q.Path)
									}
									if q.Method == http.MethodPost && q.Path == "/api/v1/assistant/conversations" && q.Body["permission_mode"] == agentPermissionDefault {
										foundDefault = true
									}
								}
								if !foundDefault {
									t.Fatalf("trusted request %d did not open own default conversation: %+v", i+1, reqs)
								}
								if restart {
									doRestart()
								}
							}
							back, _ := send(true, regOwner, "/agent 接着改", last.MessageID)
							if back.SessionID != o1.SessionID {
								t.Fatalf("owner lost direct session after trusted requests: %s", back.SessionID)
							}
						})
					}
				}
			}
		}
	})
}
