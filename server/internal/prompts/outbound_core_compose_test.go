package prompts

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOutboundCoreComposePromptGoldensAndContract(t *testing.T) {
	cases := []struct {
		name      string
		template  string
		golden    string
		render    func() string
		required  []string
		forbidden []string
	}{
		{
			name:     "im",
			template: "outbound/core_compose_im.md",
			golden:   "outbound_core_compose_im.golden",
			render:   RenderCoreComposeIM,
			required: []string{
				"Compression-first IM budget",
				"peer_dm",
				"1-3 natural spoken sentences",
				"80-120",
				"recipient.voice_calibration",
				"median_runes..p90_runes",
				"omits_greeting",
				"omits_closing",
				"punctuation",
				"~200+",
				"pre_send_warnings",
				"Anti-verbatim-mirroring",
				"thread_snippets",
				"at most 1 core question",
				"Strict anti-fact-copy for voice_calibration.exemplars",
				"NEVER copy any fact",
				"⟦rN⟧",
				"raw <at> tags",
			},
			forbidden: []string{
				">150-char updates",
				"feishu",
				"lark",
				"outbound-style",
				"proposal-brief",
			},
		},
		{
			name:     "doc",
			template: "outbound/core_compose_doc.md",
			golden:   "outbound_core_compose_doc.golden",
			render:   RenderCoreComposeDoc,
			required: []string{
				"Outcome -> Causality -> Supporting Metrics",
				"Working-note isolation",
				"for non-engineer registers",
				"cross_team",
				"general",
				"external",
				"pre_send_warnings",
				"⟦rN⟧",
				"raw <at> tags",
			},
			forbidden: []string{
				"feishu",
				"lark",
				"outbound-style",
				"proposal-brief",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := os.ReadFile(tc.template)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range string(raw) {
				if isPromptRatchetCJK(r) {
					t.Fatalf("%s must stay English single-source without CJK or fullwidth characters (found U+%04X)", tc.template, r)
				}
			}
			got := tc.render()
			path := filepath.Join("testdata", tc.golden)
			if os.Getenv("UPDATE_GOLDEN") == "1" {
				if err := os.WriteFile(path, []byte(got), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Fatalf("differs from %s:\ngot:\n%s\nwant:\n%s", path, got, string(want))
			}
			for _, marker := range tc.required {
				if !strings.Contains(got, marker) {
					t.Errorf("%s prompt missing required marker %q", tc.name, marker)
				}
			}
			lower := strings.ToLower(got)
			for _, bad := range tc.forbidden {
				if strings.Contains(lower, strings.ToLower(bad)) {
					t.Errorf("%s prompt contains forbidden token %q", tc.name, bad)
				}
			}
		})
	}
}
