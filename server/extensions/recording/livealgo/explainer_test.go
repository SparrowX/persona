package livealgo

import (
	"strings"
	"testing"
	"time"
)

func TestNormalizeTermKey(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"KV-Cache", "kv cache"},
		{"  kv   cache  ", "kv cache"},
		{"KV-Cache (Key-Value Cache)", "kv cache"},
		{"FlashAttention-2", "flashattention 2"},
		{"RLHF（基于人类反馈的强化学习）", "rlhf"},
		{"", ""},
	}
	for _, tc := range cases {
		if got := NormalizeTermKey(tc.in); got != tc.want {
			t.Errorf("NormalizeTermKey(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestExplainerWindowAndParseDedup(t *testing.T) {
	segs := []Segment{
		{Start: 0, End: 5, Text: "Welcome everyone to today's session."},
		{Start: 5, End: 12, Text: ""},
		{Start: 12, End: 25, Text: "We will compare speculative decoding against standard autoregressive sampling."},
		{Start: 25, End: 40, Text: "Notice how KV-Cache memory bandwidth dominates decode latency."},
	}
	prior, fresh, chars, next := ExplainerWindow(segs, 1, 2, 6000)
	if len(prior) != 1 || prior[0].Text != segs[0].Text {
		t.Fatalf("prior = %+v", prior)
	}
	if len(fresh) != 2 || next != 4 || chars < 80 {
		t.Fatalf("fresh=%d next=%d chars=%d", len(fresh), next, chars)
	}

	started := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	sys, usr := BuildExplainerPrompts("Systems Seminar", "ML systems lecture", "en", started, time.UTC, prior, fresh, []string{"KV-Cache"})
	if !strings.Contains(sys, `{"items": []}`) || !strings.Contains(usr, "ML systems lecture") || !strings.Contains(usr, "KV-Cache") {
		t.Fatalf("unexpected prompts:\nsys=%s\nusr=%s", sys, usr)
	}

	// Empty array skips cleanly.
	if got := ParseExplainerOutput([]byte(`{"items":[]}`), started, time.UTC, 12, 40, nil, 5); len(got) != 0 {
		t.Fatalf("empty output produced %+v", got)
	}

	// Deduplicates against existingNorm and within-batch variants, and clamps timestamp.
	raw := []byte("```json\n{\"items\":[" +
		"{\"term\":\"KV Cache\",\"at\":28,\"explanation\":\"Already explained.\"}," +
		"{\"term\":\"Speculative Decoding\",\"at\":999,\"explanation\":\"Uses a smaller draft model to propose tokens verified in parallel.\"}," +
		"{\"term\":\"speculative-decoding (drafting)\",\"at\":18,\"explanation\":\"Duplicate variant.\"}" +
		"]}\n```")
	existing := map[string]bool{NormalizeTermKey("KV-Cache"): true}
	got := ParseExplainerOutput(raw, started, time.UTC, 12, 40, existing, 5)
	if len(got) != 1 {
		t.Fatalf("parsed = %+v, want 1 unique item", got)
	}
	if got[0].Term != "Speculative Decoding" || got[0].At != 40 || got[0].Clock != "10:00" {
		t.Fatalf("item = %+v", got[0])
	}
}

func TestBuildPrivateAskPromptsIncludesAllContext(t *testing.T) {
	started := time.Date(2026, 12, 24, 14, 0, 0, 0, time.UTC)
	lines := []Segment{{Start: 65, End: 72, Text: "PagedAttention splits KV cache into fixed blocks."}}
	exps := []ExplainerRef{{ID: "exp_1", Term: "PagedAttention", At: 65, Clock: "14:01", Explanation: "Manages KV cache like OS virtual memory pages."}}
	hist := []PrivateAskTurn{{Question: "Why does fragmentation happen?", Answer: "Pre-allocating contiguous slots wastes unused capacity."}}
	sys, usr := BuildPrivateAskPrompts("Weekly Talk", "Inference optimization", "en", started, time.UTC, lines, exps, &exps[0], hist, "How much memory does it save?")
	for _, want := range []string{"private", "Inference optimization", "PagedAttention", "specifically following up", "Why does fragmentation happen?", "How much memory does it save?"} {
		if !strings.Contains(sys+"\n"+usr, want) {
			t.Errorf("prompt missing %q", want)
		}
	}
}
