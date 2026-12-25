package prompts

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// Outbound drafting surfaces must carry the three domain-neutral L1 communication
// principles: act on low-risk reversible defaults instead of fake A/B choices,
// avoid empty syncs or unneeded meetings (else ask one focused question in text),
// and open cold-start or cross-context messages with a one-line premise plus a
// direct link, while preserving every existing outbound factuality invariant.
func TestOutboundL1DraftingContract(t *testing.T) {
	for _, lang := range []string{"", "en", "zh-Hans", "ja"} {
		send := Tool("message_send", lang)
		for _, want := range []string{
			"IM (no CLI/ask_user)",
			"approval/oc_ grant",
			"verify unsure",
			"Act on low-risk reversible defaults",
			"no fake A/B",
			"empty syncs",
			"unneeded meetings",
			"else 1 text ask",
			"Cold/cross-context: 1-line premise+direct link, no bare ratios",
			"Titles/links (else role+ID), plain words",
			"no unused shorthand/unref IDs (exec/doc)",
			"group @mention 1x",
			"as-of dates (no local records)",
			"in-progress!=approved/done",
		} {
			if !strings.Contains(send.Description, want) {
				t.Errorf("message_send/%s description misses %q:\n%s", lang, want, send.Description)
			}
		}

		schema := string(send.InputSchema)
		for _, want := range []string{
			"requested_action(no if inform)",
			"disclosable_facts(positive only,no negations/pitfalls;keep scope-cuts/triggers/names/tables)",
			"decision_evidence(opt/non-dup/no fake causality)",
		} {
			if !strings.Contains(schema, want) {
				t.Errorf("message_send/%s schema misses %q:\n%s", lang, want, schema)
			}
		}

		for _, name := range []string{"inbox_suggest", "inbox_draft", "channel_reply", "bot_group_reply"} {
			tool := Tool(name, lang)
			for _, want := range []string{
				"Act on low-risk reversible defaults",
				"no fake A/B",
				"empty syncs",
				"unneeded meetings",
				"else 1 focused text ask",
				"Cold/cross-context: 1-line premise+direct link",
				"no bare ratios",
				"spoken verbs",
				"recent chat wording",
			} {
				if !strings.Contains(tool.Description, want) {
					t.Errorf("%s/%s description misses %q:\n%s", name, lang, want, tool.Description)
				}
			}
		}
	}

	for _, tc := range []struct {
		lang    string
		markers []string
	}{
		{
			lang: "English",
			markers: []string{
				"unless debugging/searching or requested",
				"Act on low-risk reversible defaults",
				"fake A/B choices",
				"empty syncs, or unneeded meetings",
				"ask 1 focused question in text",
				"1-sentence premise + direct link",
				"no bare ratios",
				"spoken verbs",
				"recent chat wording",
			},
		},
		{
			lang: "",
			markers: []string{
				"排障/检索或用户指定除外",
				"低风险可逆默认项直接推进",
				"伪 A/B 选择",
				"空洞进度同步或无必要会议",
				"1 个聚焦问题",
				"1 句背景加直达链接",
				"裸比例",
				"口语动词",
				"近期常用词",
			},
		},
		{
			lang: "日本語",
			markers: []string{
				"調査・指定以外平易に言い換える",
				"低リスク・可逆な既定案",
				"偽の A/B 選択",
				"中身のない進捗確認・不要な会議",
				"テキストで 1 点質問",
				"1 文の前提と直接リンク",
				"裸の比率でなく残項目も名前やリンクで明示",
				"口語の動詞",
				"直近の表現",
			},
		},
	} {
		rendered := RenderInboxDraft(InboxDraft{Language: tc.lang, Owner: "Alex"})
		for _, want := range tc.markers {
			if !strings.Contains(rendered, want) {
				t.Errorf("RenderInboxDraft(%q) misses %q:\n%s", tc.lang, want, rendered)
			}
		}
	}
}

// isPromptRatchetCJK matches scripts/ci/prompt_english_ratchet.py's exact CJK,
// CJK punctuation, and fullwidth Unicode ranges.
func isPromptRatchetCJK(r rune) bool {
	return (r >= 0x3000 && r <= 0x303f) ||
		(r >= 0x3040 && r <= 0x30ff) ||
		(r >= 0x3400 && r <= 0x4dbf) ||
		(r >= 0x4e00 && r <= 0x9fff) ||
		(r >= 0xac00 && r <= 0xd7af) ||
		(r >= 0xf900 && r <= 0xfaff) ||
		(r >= 0xff00 && r <= 0xffef)
}

func TestOutboundL1PromptBudgetsAndEnglishSource(t *testing.T) {
	for _, path := range []string{"mcp/inbox/message_send.md", "shared/visible_write_im.md"} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range string(raw) {
			if isPromptRatchetCJK(r) {
				t.Errorf("%s must remain English single-source without CJK or fullwidth characters (found U+%04X)", path, r)
				break
			}
		}
	}

	sharedRaw, err := os.ReadFile("shared/visible_write_im.md")
	if err != nil {
		t.Fatal(err)
	}
	if got := len(strings.TrimSpace(string(sharedRaw))); got > 287 {
		t.Errorf("shared/visible_write_im.md = %d bytes, want <= 287 bytes", got)
	}

	send := Tool("message_send", "")
	compact, err := json.Marshal(map[string]any{
		"name":         send.Name,
		"description":  send.Description,
		"input_schema": send.InputSchema,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(compact) > 1656 {
		t.Errorf("message_send JSON payload = %d bytes, want <= 1656 bytes (prompt_sizes.json baseline)", len(compact))
	}
}

func TestOutboundDocPreparePromptEnglishAndContract(t *testing.T) {
	raw, err := os.ReadFile("mcp/inbox/outbound_doc_prepare.md")
	if err != nil {
		t.Fatal(err)
	}
	template := string(raw)
	if strings.Contains(template, "if eq .Lang") || strings.Contains(template, "if .Language") {
		t.Fatal("outbound_doc_prepare.md must not carry language-specific instruction branches")
	}
	for _, r := range template {
		if isPromptRatchetCJK(r) {
			t.Fatalf("outbound_doc_prepare.md must remain English single-source without CJK or fullwidth characters (found U+%04X)", r)
		}
	}

	for _, lang := range []string{"", "en", "zh-Hans", "ja"} {
		tool := Tool("outbound_doc_prepare", lang)
		for _, want := range []string{
			"Phase 1",
			"Phase 2",
			"PERSONA_OUTBOUND_ACTION_ID",
			"non-empty raw_body",
			"written_content",
			"verbatim",
		} {
			if !strings.Contains(tool.Description, want) {
				t.Errorf("outbound_doc_prepare/%s description missing %q:\n%s", lang, want, tool.Description)
			}
		}
		joined := strings.ToLower(tool.Name + "\n" + tool.Description + "\n" + string(tool.InputSchema))
		for _, forbidden := range []string{"feishu", "lark", "outbound-style", "proposal-brief"} {
			if strings.Contains(joined, forbidden) {
				t.Errorf("outbound_doc_prepare/%s leaked vendor/extension token %q", lang, forbidden)
			}
		}
		var schema any
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
			t.Fatalf("outbound_doc_prepare/%s invalid schema: %v", lang, err)
		}
		if bad := emptySchemaEnums(schema, tool.Name); len(bad) > 0 {
			t.Errorf("outbound_doc_prepare/%s empty schema enums: %v", lang, bad)
		}
		if bad := missingSchemaTypes(schema, tool.Name, false); len(bad) > 0 {
			t.Errorf("outbound_doc_prepare/%s missing schema types: %v", lang, bad)
		}
	}
}
