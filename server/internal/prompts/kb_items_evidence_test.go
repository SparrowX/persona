package prompts

import (
	"strconv"
	"strings"
	"testing"
)

func TestKBItemsInputRendersBodyEvidence(t *testing.T) {
	preview := "Synthetic opening evidence\nSecond source line"
	in := KBItemsInput{Items: []KBItem{
		{
			Key: "docs/synthetic", Kind: "docs", Title: "Synthetic document",
			Signals: []string{"mentions", "authored"}, BodyBytes: 1234, BodyPreview: preview,
		},
		{Key: "docs/plain", Kind: "docs", Title: "Plain synthetic document"},
	}}
	got := RenderKBItemsInput(in)
	for _, want := range []string{
		"signals=mentions,authored",
		"body_bytes=1234",
		"body_preview=" + strconv.Quote(preview),
		"docs/plain",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("rendered input does not contain %q:\n%s", want, got)
		}
	}
	if strings.Count(got, "body_preview=") != 1 || strings.Count(got, "body_bytes=") != 1 {
		t.Fatalf("items without evidence must keep the old compact shape:\n%s", got)
	}
}

func TestKBItemsInputOmitsEvidenceSectionForBareItems(t *testing.T) {
	for _, language := range []string{"", "English", "日本語"} {
		in := KBItemsInput{Language: language, Items: []KBItem{
			{Key: "docs/one", Kind: "docs", Title: "Synthetic one"},
			{Key: "docs/two", Kind: "docs", Title: "Synthetic two"},
		}}
		got := RenderKBItemsInput(in)
		if strings.Contains(got, "Additional evidence") {
			t.Fatalf("language %q rendered an evidence heading for no evidence:\n%s", language, got)
		}
		if strings.Contains(got, "body_bytes=") || strings.Contains(got, "body_preview=") || strings.Contains(got, "signals=") {
			t.Fatalf("language %q rendered empty evidence:\n%s", language, got)
		}
		if !strings.HasSuffix(got, "\n") || strings.HasSuffix(got, "\n\n") {
			t.Fatalf("language %q has an unexpected trailing newline count: %q", language, got[max(0, len(got)-20):])
		}
	}
}
