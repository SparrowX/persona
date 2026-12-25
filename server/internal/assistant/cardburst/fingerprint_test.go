package cardburst

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func bashPermission(id, session, cmd string) proto.Interaction {
	raw, _ := json.Marshal(map[string]string{"command": cmd})
	return proto.Interaction{
		ID:        id,
		MachineID: "host-a",
		SessionID: session,
		Kind:      proto.IxPermission,
		ToolName:  "Bash",
		ToolInput: raw,
	}
}

func TestPatternGroupsSameCommandShapeAcrossDynamicValues(t *testing.T) {
	cases := []struct {
		name string
		a, b proto.Interaction
	}{
		{
			name: "curl downloads with varying URLs and output files",
			a:    bashPermission("ix1", "s1", "curl -sL https://cdn.example.com/assets/item-101.png -o /tmp/item-101.png"),
			b:    bashPermission("ix2", "s1", "curl -sL https://cdn.example.com/assets/item-202.png -o /tmp/item-202.png"),
		},
		{
			name: "gh pr view across PR numbers",
			a:    bashPermission("ix1", "s1", "gh pr view 101 --json title,body"),
			b:    bashPermission("ix2", "s1", "gh pr view 999 --json title,body"),
		},
		{
			name: "git fetch across branch names",
			a:    bashPermission("ix1", "s1", "git fetch origin feature-alpha"),
			b:    bashPermission("ix2", "s1", "git fetch origin feature-beta"),
		},
		{
			name: "WebFetch across different URLs",
			a: proto.Interaction{
				ID: "ix1", SessionID: "s1", Kind: proto.IxPermission, ToolName: "WebFetch",
				ToolInput: json.RawMessage(`{"url":"https://docs.example.com/page/1"}`),
			},
			b: proto.Interaction{
				ID: "ix2", SessionID: "s1", Kind: proto.IxPermission, ToolName: "WebFetch",
				ToolInput: json.RawMessage(`{"url":"https://docs.example.com/page/2"}`),
			},
		},
		{
			name: "repeated question with varying item numbers",
			a: proto.Interaction{
				ID: "ix1", SessionID: "s1", Kind: proto.IxQuestion, ToolName: "AskUserQuestion",
				Questions: []proto.Question{{Question: "Retry downloading item 1 from https://example.com/1?"}},
			},
			b: proto.Interaction{
				ID: "ix2", SessionID: "s1", Kind: proto.IxQuestion, ToolName: "AskUserQuestion",
				Questions: []proto.Question{{Question: "Retry downloading item 42 from https://example.com/42?"}},
			},
		},
		{
			name: "repeated screen command dialogs with different targets",
			a: proto.Interaction{
				ID: "scr1", SessionID: "s1", Kind: proto.IxScreen,
				Dialog: &dialogwire.Dialog{
					Question: "Allow command?",
					Command:  "curl -s https://example.com/a.tar.gz -o /tmp/a.tar.gz",
					Options:  []dialogwire.Option{{Label: "Yes"}, {Label: "No"}},
				},
			},
			b: proto.Interaction{
				ID: "scr2", SessionID: "s1", Kind: proto.IxScreen,
				Dialog: &dialogwire.Dialog{
					Question: "Allow command?",
					Command:  "curl -s https://example.com/b.tar.gz -o /tmp/b.tar.gz",
					Options:  []dialogwire.Option{{Label: "Yes"}, {Label: "No"}},
				},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fpA, labelA, _ := Pattern(tc.a)
			fpB, labelB, _ := Pattern(tc.b)
			if fpA != fpB {
				t.Fatalf("expected matching fingerprint:\n  a=%s (%s)\n  b=%s (%s)", fpA, labelA, fpB, labelB)
			}
		})
	}
}

func TestPatternNeverConflatesDistinctActionsOrRiskClasses(t *testing.T) {
	baseCurl := bashPermission("ix1", "s1", "curl -s https://api.example.com/items/1")
	outwardCurl := baseCurl
	outwardCurl.OutwardWrite = true
	irreversibleCurl := baseCurl
	irreversibleCurl.DecisionClass = proto.DecisionIrreversible
	moneyCurl := baseCurl
	moneyCurl.DecisionClass = proto.DecisionMoney
	secretCurl := baseCurl
	secretCurl.Secret = true
	privateCurl := baseCurl
	privateCurl.Private = true
	gatedRead := baseCurl
	gatedRead.GatedCommand = &proto.GatedCommandSummary{Risk: proto.GatedCommandRead}
	gatedWrite := baseCurl
	gatedWrite.GatedCommand = &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite}
	gatedScript := baseCurl
	gatedScript.GatedCommand = &proto.GatedCommandSummary{Risk: proto.GatedCommandWrite, Script: true}

	cases := []struct {
		name string
		a, b proto.Interaction
	}{
		{
			name: "curl GET vs curl DELETE",
			a:    baseCurl,
			b:    bashPermission("ix2", "s1", "curl -s -X DELETE https://api.example.com/items/1"),
		},
		{
			name: "curl GET vs curl POST with data",
			a:    baseCurl,
			b:    bashPermission("ix2", "s1", "curl -s -X POST -d '{\"ok\":true}' https://api.example.com/items/1"),
		},
		{
			name: "rm vs rm -rf",
			a:    bashPermission("ix1", "s1", "rm /tmp/foo.txt"),
			b:    bashPermission("ix2", "s1", "rm -rf /tmp/foo.txt"),
		},
		{
			name: "ls vs rm on same path",
			a:    bashPermission("ix1", "s1", "ls /tmp/foo.txt"),
			b:    bashPermission("ix2", "s1", "rm /tmp/foo.txt"),
		},
		{
			name: "git fetch vs git push",
			a:    bashPermission("ix1", "s1", "git fetch origin main"),
			b:    bashPermission("ix2", "s1", "git push origin main"),
		},
		{
			name: "git push vs git push --force",
			a:    bashPermission("ix1", "s1", "git push origin main"),
			b:    bashPermission("ix2", "s1", "git push --force origin main"),
		},
		{
			name: "gh pr view vs gh pr merge",
			a:    bashPermission("ix1", "s1", "gh pr view 42"),
			b:    bashPermission("ix2", "s1", "gh pr merge 42"),
		},
		{
			name: "plain command vs output redirection",
			a:    bashPermission("ix1", "s1", "cat /tmp/a.txt"),
			b:    bashPermission("ix2", "s1", "cat /tmp/a.txt > /tmp/b.txt"),
		},
		{
			name: "plain command vs command substitution",
			a:    bashPermission("ix1", "s1", "echo hello"),
			b:    bashPermission("ix2", "s1", "echo $(rm -rf /tmp/x)"),
		},
		{
			name: "Read tool vs Write tool",
			a:    proto.Interaction{ID: "ix1", SessionID: "s1", Kind: proto.IxPermission, ToolName: "Read"},
			b:    proto.Interaction{ID: "ix2", SessionID: "s1", Kind: proto.IxPermission, ToolName: "Write"},
		},
		{
			name: "MCP tool distinct action verbs",
			a: proto.Interaction{
				ID: "ix1", SessionID: "s1", Kind: proto.IxPermission, ToolName: "mcp__tracker__issue",
				ToolInput: json.RawMessage(`{"action":"read","id":"1"}`),
			},
			b: proto.Interaction{
				ID: "ix2", SessionID: "s1", Kind: proto.IxPermission, ToolName: "mcp__tracker__issue",
				ToolInput: json.RawMessage(`{"action":"delete","id":"1"}`),
			},
		},
		{name: "OutwardWrite gate separation", a: baseCurl, b: outwardCurl},
		{name: "DecisionIrreversible gate separation", a: baseCurl, b: irreversibleCurl},
		{name: "DecisionMoney vs DecisionIrreversible", a: moneyCurl, b: irreversibleCurl},
		{name: "Secret flag separation", a: baseCurl, b: secretCurl},
		{name: "Private flag separation", a: baseCurl, b: privateCurl},
		{name: "GatedCommand read vs write", a: gatedRead, b: gatedWrite},
		{name: "GatedCommand non-script vs script", a: gatedWrite, b: gatedScript},
		{
			name: "owner-decides bash script vs ordinary bash script",
			a:    bashPermission("ix1", "s1", "python3 build.py"),
			b:    bashPermission("ix2", "s1", "python3 delete.py"),
		},
		{
			name: "owner-decides plan vs ordinary plan sharing first line",
			a: proto.Interaction{
				ID: "ix1", SessionID: "s1", Kind: proto.IxPlan,
				Plan: "Release checklist\n1. Run unit tests",
			},
			b: proto.Interaction{
				ID: "ix2", SessionID: "s1", Kind: proto.IxPlan,
				Plan: "Release checklist\n1. Delete stale production records",
			},
		},
		{
			name: "distinct questions",
			a: proto.Interaction{
				ID: "ix1", SessionID: "s1", Kind: proto.IxQuestion, ToolName: "AskUserQuestion",
				Questions: []proto.Question{{Question: "Which storage backend should we configure?"}},
			},
			b: proto.Interaction{
				ID: "ix2", SessionID: "s1", Kind: proto.IxQuestion, ToolName: "AskUserQuestion",
				Questions: []proto.Question{{Question: "Should we deploy the release to staging now?"}},
			},
		},
		{
			name: "permission vs question",
			a:    baseCurl,
			b: proto.Interaction{
				ID: "ix2", SessionID: "s1", Kind: proto.IxQuestion, ToolName: "Bash",
				Questions: []proto.Question{{Question: "curl -s https://api.example.com/items/1"}},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fpA, labelA, _ := Pattern(tc.a)
			fpB, labelB, _ := Pattern(tc.b)
			if fpA == fpB {
				t.Fatalf("expected distinct fingerprints but both were %s (%s vs %s)", fpA, labelA, labelB)
			}
		})
	}
}

func TestEligibleExcludesDedicatedFlows(t *testing.T) {
	if Eligible(proto.Interaction{Kind: proto.IxPermission}) {
		t.Fatal("empty SessionID must not be eligible")
	}
	if Eligible(proto.Interaction{SessionID: "s1", Kind: proto.IxPermission, OwnerProposal: true}) {
		t.Fatal("OwnerProposal must not be eligible")
	}
	if Eligible(proto.Interaction{SessionID: "s1", Kind: proto.IxPermission, ApprovalBatchID: "b1"}) {
		t.Fatal("ApprovalBatchID must not be eligible")
	}
	if Eligible(proto.Interaction{SessionID: "s1", Kind: proto.IxPermission, ContinueApprovalID: "a1"}) {
		t.Fatal("ContinueApprovalID must not be eligible")
	}
	if Eligible(proto.Interaction{SessionID: "s1", Kind: proto.IxPermission, ToolName: proto.SecretHandoffTool}) {
		t.Fatal("SecretHandoffTool must not be eligible")
	}
	if Eligible(proto.Interaction{SessionID: "s1", Kind: proto.IxPermission, MirrorOf: "orig"}) {
		t.Fatal("MirrorOf display copy must not be eligible")
	}
	if !Eligible(proto.Interaction{SessionID: "s1", Kind: proto.IxPermission, ToolName: "Bash"}) {
		t.Fatal("ordinary permission card must be eligible")
	}
}

func TestPositiveResolutionSemantics(t *testing.T) {
	allow := true
	deny := false
	perm := proto.Interaction{Kind: proto.IxPermission}
	plan := proto.Interaction{Kind: proto.IxPlan}
	q := proto.Interaction{Kind: proto.IxQuestion}
	scr := proto.Interaction{Kind: proto.IxScreen}

	if !PositiveResolution(perm, proto.Resolution{Allow: &allow}, "resolved") {
		t.Fatal("permission Allow=true must be positive")
	}
	if PositiveResolution(perm, proto.Resolution{Allow: &deny}, "resolved") {
		t.Fatal("permission Allow=false must NOT be positive")
	}
	if PositiveResolution(perm, proto.Resolution{Allow: &allow, Dismiss: true}, "resolved") {
		t.Fatal("dismissed permission must NOT be positive")
	}
	if PositiveResolution(perm, proto.Resolution{Allow: &allow}, "expired") {
		t.Fatal("expired permission must NOT be positive")
	}
	if !PositiveResolution(plan, proto.Resolution{Approve: &allow}, "resolved") {
		t.Fatal("plan Approve=true must be positive")
	}
	if PositiveResolution(plan, proto.Resolution{Approve: &deny}, "resolved") {
		t.Fatal("plan Approve=false must NOT be positive")
	}
	if !PositiveResolution(q, proto.Resolution{Answers: map[string]string{"Q": "A"}}, "resolved") {
		t.Fatal("answered question must be positive")
	}
	if PositiveResolution(q, proto.Resolution{Cancel: true}, "resolved") {
		t.Fatal("cancelled question must NOT be positive")
	}
	if !PositiveResolution(scr, proto.Resolution{Option: "1"}, "resolved") {
		t.Fatal("answered screen dialog must be positive")
	}
}

// An outward send's fingerprint keeps where it goes and drops what it says (#23404): sends to different chats or
// people never count as one repeated request, and repeated sends to one place still do.
func TestPatternKeepsOutwardRecipientButNotText(t *testing.T) {
	message := func(chat, text string) proto.Interaction {
		return proto.Interaction{Kind: proto.IxPermission, SessionID: "s1", ToolName: "message_send", OutwardWrite: true,
			DecisionClass: proto.DecisionOutward, EditableText: text,
			Summary: "Send this message?\nChannel: chat\nChat: " + chat + "\nSender: Bot\n\nMessage:\n" + text}
	}
	mail := func(to, body, key string) proto.Interaction {
		raw, _ := json.Marshal(map[string]string{"to": to, "subject": "Hi " + body, "body": body, "idempotency_key": key})
		return proto.Interaction{Kind: proto.IxPermission, SessionID: "s1", ToolName: "mail_send", ToolInput: raw}
	}
	fp := func(ix proto.Interaction) string { f, _, _ := Pattern(ix); return f }

	for _, tc := range []struct {
		name string
		a, b proto.Interaction
		same bool
	}{
		{"one chat, two texts", message("Release Group", "Build is green."), message("Release Group", "Deploy starts now."), true},
		{"two chats, one text", message("Release Group", "Build is green."), message("Design Group", "Build is green."), false},
		{"a text naming the chat", message("Release Group", "Release Group"), message("Release Group", "Other words"), true},
		{"one address, two mails", mail("a@example.test", "first", "k1"), mail("a@example.test", "second", "k2"), true},
		{"two addresses, one mail", mail("a@example.test", "same", "k1"), mail("b@example.test", "same", "k1"), false},
	} {
		if got := fp(tc.a) == fp(tc.b); got != tc.same {
			t.Errorf("%s: same fingerprint = %v, want %v", tc.name, got, tc.same)
		}
	}

	// Not an outward send: two targets of one ordinary tool still coalesce as before.
	read := func(target string) proto.Interaction {
		raw, _ := json.Marshal(map[string]string{"target": target})
		return proto.Interaction{Kind: proto.IxPermission, SessionID: "s1", ToolName: "inspect_status", ToolInput: raw}
	}
	if fp(read("one")) != fp(read("two")) {
		t.Error("a non-outward tool's targets now split its pattern")
	}
	// The hash, not the address, is what the fingerprint holds.
	if f := fp(mail("a@example.test", "x", "k")); strings.Contains(f, "example.test") {
		t.Errorf("fingerprint carries the recipient in clear: %q", f)
	}
}

type testOutwardCardSpec struct {
	lang         i18n.Lang
	channel      string
	chat         string
	sender       string
	scope        string
	replyLine    string
	mentionsLine string
	body         string
	privateFlag  bool
	privacyLine  bool
	hardBlockCnt int
	hardBlockMsg string
	warnings     []string
	coordDetails string
	liveNotice   bool
	staleDoc     bool
	missingDec   bool
	dialectRes   bool
}

func buildLocalizedOutwardCard(spec testOutwardCardSpec) proto.Interaction {
	lines := []string{
		i18n.T(spec.lang, "assistant-outbound.send_confirm", i18n.Args{
			"channel":  spec.channel,
			"target":   spec.chat,
			"identity": spec.sender,
		}),
	}
	if spec.scope != "" {
		lines = append(lines, i18n.T(spec.lang, "assistant-outbound.send_scope", i18n.Args{"scope": spec.scope}))
	}
	if spec.replyLine != "" {
		lines = append(lines, spec.replyLine)
	}
	if spec.mentionsLine != "" {
		lines = append(lines, spec.mentionsLine)
	}
	if spec.missingDec {
		lines = append(lines, i18n.T(spec.lang, "assistant-outbound.group_review_missing_decision"))
	}
	if spec.dialectRes {
		lines = append(lines, i18n.T(spec.lang, "assistant-outbound.compose_dialect_residual"))
	}
	if len(spec.warnings) > 0 {
		sep := i18n.T(spec.lang, "assistant-outbound.compose_pre_send_warnings_sep")
		lines = append(lines, i18n.T(spec.lang, "assistant-outbound.compose_pre_send_warnings", i18n.Args{
			"warnings": strings.Join(spec.warnings, sep),
		}))
	}
	if spec.staleDoc {
		lines = append(lines, i18n.T(spec.lang, "assistant-outbound.doc_stale_local_hint"))
	}
	if spec.coordDetails != "" {
		lines = append(lines, i18n.T(spec.lang, "assistant-outbound.coord_card_prefix", i18n.Args{
			"details": spec.coordDetails,
		}))
	}
	if spec.liveNotice {
		lines = append(lines, i18n.T(spec.lang, "assistant-outbound.coord_live_send_notice", i18n.Args{
			"time":  "10:15",
			"actor": i18n.T(spec.lang, "assistant-outbound.coord_origin_main"),
		}))
	}
	summary := strings.Join(lines, "\n") + "\n\n" + i18n.T(spec.lang, "assistant-outbound.send_body", i18n.Args{
		"text": spec.body,
	})
	if spec.privacyLine {
		summary = i18n.T(spec.lang, "assistant-outbound.privacy_review") + "\n\n" + summary
	}
	if spec.hardBlockCnt > 0 {
		warn := i18n.T(spec.lang, "assistant-outbound.voice_lint_hard_block_warning", i18n.Args{
			"count":   spec.hardBlockCnt,
			"summary": spec.hardBlockMsg,
		})
		summary = warn + "\n\n" + summary
	}
	return proto.Interaction{
		ID:            "ix-out",
		SessionID:     "s1",
		Kind:          proto.IxPermission,
		ToolName:      "message_send",
		OutwardWrite:  true,
		Private:       spec.privateFlag,
		DecisionClass: proto.DecisionOutward,
		EditableText:  spec.body,
		Summary:       summary,
	}
}

func TestOutwardRecipientStripsLocalizedAdvisoryHintsAcrossLocales(t *testing.T) {
	fp := func(ix proto.Interaction) string {
		f, _, _ := Pattern(ix)
		return f
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		t.Run(string(lang), func(t *testing.T) {
			base := testOutwardCardSpec{
				lang:         lang,
				channel:      "larkcli",
				chat:         "Release Group (oc_release_1)",
				sender:       i18n.T(lang, "assistant-outbound.bot"),
				scope:        i18n.T(lang, "assistant-outbound.scope_group", i18n.Args{"name": "Release Group"}),
				replyLine:    i18n.T(lang, "assistant-outbound.send_reply", i18n.Args{"id": "om_100"}),
				mentionsLine: i18n.T(lang, "assistant-outbound.send_mentions", i18n.Args{"mentions": "@Alice"}),
				body:         "Build is green and ready.",
			}
			baseFP := fp(buildLocalizedOutwardCard(base))

			// Varying advisory hints and message text to the SAME recipient must keep an identical fingerprint.
			allHints := base
			allHints.body = "Canary promoted to 50% with zero errors."
			allHints.hardBlockCnt = 2
			allHints.hardBlockMsg = "Unverified rollout number"
			allHints.warnings = []string{"Term X9-gate kept verbatim", "Confirm rollout owner before merge"}
			allHints.coordDetails = "2 recent send(s) to this chat (10:12, main)"
			allHints.liveNotice = true
			allHints.staleDoc = true
			allHints.missingDec = true
			allHints.dialectRes = true
			if got := fp(buildLocalizedOutwardCard(allHints)); got != baseFP {
				t.Fatalf("lang=%s: advisory hints split fingerprint: got %s, want %s", lang, got, baseFP)
			}

			// Different recipient chat MUST produce a distinct fingerprint.
			otherChat := base
			otherChat.chat = "Design Group (oc_design_2)"
			if got := fp(buildLocalizedOutwardCard(otherChat)); got == baseFP {
				t.Fatalf("lang=%s: distinct chat coalesced into %s", lang, baseFP)
			}

			// Different reply target MUST produce a distinct fingerprint.
			otherReply := base
			otherReply.replyLine = i18n.T(lang, "assistant-outbound.send_reply_thread", i18n.Args{"id": "om_200"})
			if got := fp(buildLocalizedOutwardCard(otherReply)); got == baseFP {
				t.Fatalf("lang=%s: distinct reply target coalesced into %s", lang, baseFP)
			}

			// Different mentions MUST produce a distinct fingerprint.
			otherMentions := base
			otherMentions.mentionsLine = i18n.T(lang, "assistant-outbound.send_mentions", i18n.Args{"mentions": "@Bob"})
			if got := fp(buildLocalizedOutwardCard(otherMentions)); got == baseFP {
				t.Fatalf("lang=%s: distinct mentions coalesced into %s", lang, baseFP)
			}

			// Privacy review line AND Private=true MUST stay isolated from non-private cards.
			privLineOnly := base
			privLineOnly.privacyLine = true
			if got := fp(buildLocalizedOutwardCard(privLineOnly)); got == baseFP {
				t.Fatalf("lang=%s: privacy_review line was stripped and coalesced into %s", lang, baseFP)
			}
			privFlag := base
			privFlag.privateFlag = true
			privFlag.privacyLine = true
			if got := fp(buildLocalizedOutwardCard(privFlag)); got == baseFP {
				t.Fatalf("lang=%s: Private=true card coalesced into %s", lang, baseFP)
			}
		})
	}
}

func TestOutwardRecipientHintRegressionCases(t *testing.T) {
	fp := func(ix proto.Interaction) string {
		f, _, _ := Pattern(ix)
		return f
	}
	// Regression 1: hard-block warning prepended above privacy_review with blank-line separator
	// matches privacy_review card without hard-block warning.
	for _, lang := range i18n.Langs {
		privBase := testOutwardCardSpec{
			lang:        lang,
			channel:     "larkcli",
			chat:        "Ops (oc_ops_1)",
			sender:      i18n.T(lang, "assistant-outbound.user"),
			body:        "First draft",
			privateFlag: true,
			privacyLine: true,
		}
		privWithHardBlock := privBase
		privWithHardBlock.body = "Second draft"
		privWithHardBlock.hardBlockCnt = 1
		privWithHardBlock.hardBlockMsg = "Commitment risk"
		privWithHardBlock.warnings = []string{strings.Repeat("verify-metric-", 25) + "…"}
		if fp(buildLocalizedOutwardCard(privBase)) != fp(buildLocalizedOutwardCard(privWithHardBlock)) {
			t.Fatalf("lang=%s: private card with hard-block + clipped warnings diverged from private baseline", lang)
		}
	}

	// Regression 2: empty-arg compose_pre_send_warnings, coord_card_prefix, empty-summary
	// voice_lint_hard_block_warning, and coord_live_send_notice_notime + same_payload_sent_suffix
	// all strip cleanly across en, zh-Hans, and ja.
	for _, lang := range i18n.Langs {
		base := testOutwardCardSpec{
			lang:    lang,
			channel: "larkcli",
			chat:    "Team (oc_team_9)",
			sender:  i18n.T(lang, "assistant-outbound.bot"),
			body:    "Status update.",
		}
		card := buildLocalizedOutwardCard(base)
		baseFP := fp(card)

		emptyWarn := strings.TrimSpace(i18n.T(lang, "assistant-outbound.compose_pre_send_warnings", i18n.Args{"warnings": ""}))
		emptyCoord := strings.TrimSpace(i18n.T(lang, "assistant-outbound.coord_card_prefix", i18n.Args{"details": ""}))
		emptyHardBlock := i18n.T(lang, "assistant-outbound.voice_lint_hard_block_warning", i18n.Args{"count": 2, "summary": ""})
		liveNoTime := i18n.T(lang, "assistant-outbound.coord_live_send_notice_notime", i18n.Args{
			"actor": i18n.T(lang, "assistant-outbound.coord_origin_leader"),
		}) + i18n.T(lang, "assistant-outbound.coord_same_payload_sent_suffix")

		card.Summary = emptyHardBlock + "\n\n" + emptyWarn + "\n" + emptyCoord + "\n" + liveNoTime + "\n\n" + card.Summary
		if fp(card) != baseFP {
			t.Fatalf("lang=%s: empty-arg/empty-summary/live-notime hint lines diverged from baseline", lang)
		}
	}

	// Regression 3: adversarial chat names or reply previews starting with hint prefixes MUST NOT
	// be stripped (the metadata label precedes the user-controlled text), and send_reply_preview,
	// send_reply_thread_preview, and send_mentions_plain_text remain distinct.
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		warnPrefix := i18n.T(lang, "assistant-outbound.compose_pre_send_warnings", i18n.Args{"warnings": "Ops"})
		coordPrefix := i18n.T(lang, "assistant-outbound.coord_card_prefix", i18n.Args{"details": "Ops"})
		base := testOutwardCardSpec{
			lang:    lang,
			channel: "larkcli",
			chat:    "Normal Group (oc_norm_1)",
			sender:  i18n.T(lang, "assistant-outbound.bot"),
			body:    "Update.",
		}
		baseFP := fp(buildLocalizedOutwardCard(base))

		advChatA := base
		advChatA.chat = warnPrefix + " (oc_adv_1)"
		advChatB := base
		advChatB.chat = coordPrefix + " (oc_adv_2)"
		if fp(buildLocalizedOutwardCard(advChatA)) == baseFP || fp(buildLocalizedOutwardCard(advChatB)) == baseFP ||
			fp(buildLocalizedOutwardCard(advChatA)) == fp(buildLocalizedOutwardCard(advChatB)) {
			t.Fatalf("lang=%s: adversarial chat name starting with hint prefix was stripped or coalesced", lang)
		}

		replyPrevA := base
		replyPrevA.replyLine = i18n.T(lang, "assistant-outbound.send_reply_preview", i18n.Args{"id": "om_1", "preview": warnPrefix})
		replyPrevB := base
		replyPrevB.replyLine = i18n.T(lang, "assistant-outbound.send_reply_thread_preview", i18n.Args{"id": "om_1", "preview": coordPrefix})
		if fp(buildLocalizedOutwardCard(replyPrevA)) == baseFP || fp(buildLocalizedOutwardCard(replyPrevB)) == baseFP ||
			fp(buildLocalizedOutwardCard(replyPrevA)) == fp(buildLocalizedOutwardCard(replyPrevB)) {
			t.Fatalf("lang=%s: send_reply_preview / send_reply_thread_preview was stripped or coalesced", lang)
		}

		plainMentions := base
		plainMentions.mentionsLine = i18n.T(lang, "assistant-outbound.send_mentions_plain_text", i18n.Args{"mentions": "@Alice"})
		if fp(buildLocalizedOutwardCard(plainMentions)) == baseFP {
			t.Fatalf("lang=%s: send_mentions_plain_text was stripped and coalesced with base", lang)
		}
	}
}

func TestOutwardRecipientHintInvarianceRapid(t *testing.T) {
	langs := slices.Clone(i18n.Langs)
	chats := []string{"Release Group (oc_rel_1)", "Platform Sync (oc_plat_2)", "Partner Chat (oc_ext_3)"}
	senders := []string{"bot", "user"}
	replies := []string{"", "reply:om_111", "thread:om_222"}
	mentionSets := []string{"", "@Alice", "@Bob, @Carol"}
	bodies := []string{
		"Build passed all checks.",
		"Deploying canary to 25% now.\nWill monitor for 30m.",
		"Release Group (oc_rel_1)",
		"Follow-up status ready for review.",
	}
	warningPool := []string{
		"Confirm denominator before claiming launch",
		"Unverified internal code kept verbatim",
		"Based only on local records",
		"Check latest rollout window",
	}
	coordPool := []string{
		"",
		"1 recent send(s) to this chat (09:30, main)",
		"3 recent send(s) to this chat (14:05, leader); 1 other pending approval card(s) to this chat",
	}
	hardCounts := []int{0, 1, 2, 5, 14}
	hardMsgs := []string{"", "Numeric mismatch", "Unprompted commitment", "Polarity flip"}

	makeReplyLine := func(lang i18n.Lang, tag string) string {
		if id, ok := strings.CutPrefix(tag, "reply:"); ok {
			return i18n.T(lang, "assistant-outbound.send_reply", i18n.Args{"id": id})
		}
		if id, ok := strings.CutPrefix(tag, "thread:"); ok {
			return i18n.T(lang, "assistant-outbound.send_reply_thread", i18n.Args{"id": id})
		}
		return ""
	}
	makeMentionsLine := func(lang i18n.Lang, m string) string {
		if m == "" {
			return ""
		}
		return i18n.T(lang, "assistant-outbound.send_mentions", i18n.Args{"mentions": m})
	}

	langHits := make(map[i18n.Lang]int, len(langs))
	var privTrueHits, privFalseHits, hardBlockHits, warnHits, coordHits, liveHits, staleHits, missingDecHits, dialectHits int

	rapid.Check(t, func(rt *rapid.T) {
		lang := rapid.SampledFrom(langs).Draw(rt, "lang")
		chat := rapid.SampledFrom(chats).Draw(rt, "chat")
		senderKey := rapid.SampledFrom(senders).Draw(rt, "sender")
		replyTag := rapid.SampledFrom(replies).Draw(rt, "reply")
		mentions := rapid.SampledFrom(mentionSets).Draw(rt, "mentions")
		priv := rapid.Bool().Draw(rt, "private")

		bodyA := rapid.SampledFrom(bodies).Draw(rt, "bodyA")
		bodyB := rapid.SampledFrom(bodies).Draw(rt, "bodyB")

		baseSpec := testOutwardCardSpec{
			lang:         lang,
			channel:      "larkcli",
			chat:         chat,
			sender:       i18n.T(lang, "assistant-outbound."+senderKey),
			replyLine:    makeReplyLine(lang, replyTag),
			mentionsLine: makeMentionsLine(lang, mentions),
			body:         bodyA,
			privateFlag:  priv,
			privacyLine:  priv,
		}
		hintSpec := baseSpec
		hintSpec.body = bodyB
		hintSpec.hardBlockCnt = rapid.SampledFrom(hardCounts).Draw(rt, "hardCount")
		hintSpec.hardBlockMsg = rapid.SampledFrom(hardMsgs).Draw(rt, "hardMsg")
		hintSpec.warnings = rapid.SliceOfN(rapid.SampledFrom(warningPool), 0, 4).Draw(rt, "warnings")
		hintSpec.coordDetails = rapid.SampledFrom(coordPool).Draw(rt, "coord")
		hintSpec.liveNotice = rapid.Bool().Draw(rt, "liveNotice")
		hintSpec.staleDoc = rapid.Bool().Draw(rt, "staleDoc")
		hintSpec.missingDec = rapid.Bool().Draw(rt, "missingDec")
		hintSpec.dialectRes = rapid.Bool().Draw(rt, "dialectRes")

		langHits[lang]++
		if priv {
			privTrueHits++
		} else {
			privFalseHits++
		}
		if hintSpec.hardBlockCnt > 0 {
			hardBlockHits++
		}
		if len(hintSpec.warnings) > 0 {
			warnHits++
		}
		if hintSpec.coordDetails != "" {
			coordHits++
		}
		if hintSpec.liveNotice {
			liveHits++
		}
		if hintSpec.staleDoc {
			staleHits++
		}
		if hintSpec.missingDec {
			missingDecHits++
		}
		if hintSpec.dialectRes {
			dialectHits++
		}

		fpBase, _, _ := Pattern(buildLocalizedOutwardCard(baseSpec))
		fpHints, _, _ := Pattern(buildLocalizedOutwardCard(hintSpec))
		if fpBase != fpHints {
			rt.Fatalf("same recipient diverged under advisory hints: lang=%s base=%s hints=%s", lang, fpBase, fpHints)
		}

		// Varying recipient chat, reply target, mentions, or privacy state MUST stay distinct.
		otherChats := slices.DeleteFunc(slices.Clone(chats), func(c string) bool { return c == chat })
		diffChat := baseSpec
		diffChat.chat = rapid.SampledFrom(otherChats).Draw(rt, "otherChat")
		if fpDiff, _, _ := Pattern(buildLocalizedOutwardCard(diffChat)); fpDiff == fpBase {
			rt.Fatalf("different chat %q coalesced with %q (lang=%s)", diffChat.chat, chat, lang)
		}

		otherReplies := slices.DeleteFunc(slices.Clone(replies), func(r string) bool { return r == replyTag })
		diffReply := baseSpec
		diffReply.replyLine = makeReplyLine(lang, rapid.SampledFrom(otherReplies).Draw(rt, "otherReply"))
		if fpDiff, _, _ := Pattern(buildLocalizedOutwardCard(diffReply)); fpDiff == fpBase {
			rt.Fatalf("different reply target coalesced with %q (lang=%s)", replyTag, lang)
		}

		otherMentions := slices.DeleteFunc(slices.Clone(mentionSets), func(m string) bool { return m == mentions })
		diffMentions := baseSpec
		diffMentions.mentionsLine = makeMentionsLine(lang, rapid.SampledFrom(otherMentions).Draw(rt, "otherMentions"))
		if fpDiff, _, _ := Pattern(buildLocalizedOutwardCard(diffMentions)); fpDiff == fpBase {
			rt.Fatalf("different mentions coalesced with %q (lang=%s)", mentions, lang)
		}

		diffPriv := baseSpec
		diffPriv.privacyLine = !priv
		if fpDiff, _, _ := Pattern(buildLocalizedOutwardCard(diffPriv)); fpDiff == fpBase {
			rt.Fatalf("toggled privacy_review line coalesced (lang=%s priv=%v)", lang, priv)
		}
	})

	for _, lang := range langs {
		if langHits[lang] == 0 {
			t.Fatalf("rapid coverage gap: lang %s hit 0 times", lang)
		}
	}
	if privTrueHits == 0 || privFalseHits == 0 || hardBlockHits == 0 || warnHits == 0 ||
		coordHits == 0 || liveHits == 0 || staleHits == 0 || missingDecHits == 0 || dialectHits == 0 {
		t.Fatalf("rapid coverage gap: priv=(%d,%d) hard=%d warn=%d coord=%d live=%d stale=%d missingDec=%d dialect=%d",
			privTrueHits, privFalseHits, hardBlockHits, warnHits, coordHits, liveHits, staleHits, missingDecHits, dialectHits)
	}
}
