package assistantwire

import (
	"strings"
	"testing"
	"unicode"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/proto"
)

// gateTexts are error lines each classifier takes, near misses, and ordinary last words: every one is read both through
// the classifier (its literal check first) and by its pattern alone.
var gateTexts = []string{
	"",
	" ",
	"All tests pass.",
	"The plan is ready for review.",
	"You've hit your session limit · resets 4:20pm (Asia/Shanghai)",
	"You’ve hit your weekly limit · resets Sep 28, 4pm",
	"  You've hit your Opus limit · resets 9pm\n",
	"You've hit your target of 90%. Next, the rate limit",
	"you've hit your session limit",
	"Individual quota reached",
	"⚠️ RESOURCE_EXHAUSTED (code 429): Third-party quota reached for this model",
	"RESOURCE_EXHAUSTED: Individual quota reached",
	"The individual quota reached its end, the reply says",
	"Prompt is too long",
	"prompt is too long.",
	"PROMPT IS TOO LONG · automatic compaction failed: no summary",
	"Prompt iſ too long",
	"Prompt is too long means your request exceeds the model window.",
	"mediaResolve: request inline media budget exceeded: 26214400 > 25165824",
	"pre-invocation hook: media: resolving message[3] media: mediaResolve: request media exceeds limit 25165824",
	"Resolving message[12] media: MEDIARESOLVE: inline media budget exceeded",
	"Request inline media budget exceeded",
	"API Error: mediaResolve: inline media budget exceeded",
	"API 错误：request inline media budget exceeded by 3 MiB", // i18n-ignore: hub notice prefix
	"The reply quotes mediaResolve: inline media budget exceeded",
	"request media exceeds limit 25165824",
	"request media exceeds limit",
	"Media library updated; resolve the remaining conflicts.",
	"The 'gpt-5' model is not supported when using Codex with a ChatGPT account.",
	"The 'x' model is not supported when using this\naccount",
	"the 'x' model is not supported when using y",
	"plans, reviews and merges",
	"Ready to merge.",
}

// The literal checks only keep texts that cannot match away from the patterns: each classifier answers as its pattern
// alone does, on the line and on the line after other words.
func TestClassifierGatesAnswerAsTheirPatterns(t *testing.T) {
	trimmed := func(s string) string { return strings.TrimSpace(s) }
	canonicalMedia := func(s string) string {
		s = strings.TrimSpace(s)
		if rest, ok := strings.CutPrefix(s, "API Error:"); ok {
			return strings.TrimSpace(rest)
		} else if rest, ok := strings.CutPrefix(s, "API 错误："); ok { // i18n-ignore: hub notice prefix
			return strings.TrimSpace(rest)
		}
		return s
	}
	for _, c := range []struct {
		name string
		got  func(string) bool
		want func(string) bool
	}{
		{"UsageLimitText", UsageLimitText, func(s string) bool {
			return usageLimitLine().MatchString(trimmed(s)) || GatewayQuotaText(s) || agyQuotaLine().MatchString(trimmed(s))
		}},
		{"AgyQuotaText", AgyQuotaText, func(s string) bool { return agyQuotaLine().MatchString(trimmed(s)) }},
		{"ContextTooLongCanonicalLine", ContextTooLongCanonicalLine, func(s string) bool {
			return contextTooLongCanonicalLineRe().MatchString(trimmed(s))
		}},
		{"InlineMediaBudgetErrorText", InlineMediaBudgetErrorText, func(s string) bool {
			return inlineMediaBudgetRe().MatchString(trimmed(s))
		}},
		{"InlineMediaBudgetCanonicalLine", InlineMediaBudgetCanonicalLine, func(s string) bool {
			return inlineMediaBudgetCanonicalLineRe().MatchString(canonicalMedia(s))
		}},
		{"CutOff", CutOff, cutOffByPatterns},
	} {
		matched := 0
		for _, text := range gateTexts {
			for _, s := range []string{text, "Summary: " + text, strings.ToUpper(text), strings.ToLower(text)} {
				want := c.want(s)
				if got := c.got(s); got != want {
					t.Errorf("%s(%q) = %v, its pattern says %v", c.name, s, got, want)
				}
				if want {
					matched++
				}
			}
		}
		if matched == 0 {
			t.Errorf("%s: no text of the corpus matches, so the check proves nothing", c.name)
		}
	}
}

// cutOffByPatterns is CutOff with every pattern run on its own, no literal looked for first.
func cutOffByPatterns(answer string) bool {
	answer = strings.TrimSpace(answer)
	const sealedPrefix = "this conversation was compacted natively by "
	if len(answer) >= len(sealedPrefix) && strings.EqualFold(answer[:len(sealedPrefix)], sealedPrefix) &&
		proto.UnrecoverableTurnErrorCode(answer) != "" {
		return true
	}
	media := answer
	if rest, ok := strings.CutPrefix(media, "API Error:"); ok {
		media = strings.TrimSpace(rest)
	} else if rest, ok := strings.CutPrefix(media, "API 错误："); ok { // i18n-ignore: hub notice prefix
		media = strings.TrimSpace(rest)
	}
	return startsWithAny(answer, APIErrorMarkers) || startsWithAny(answer, refusalMarkers) ||
		usageLimitLine().MatchString(answer) || GatewayQuotaText(answer) || agyQuotaLine().MatchString(answer) ||
		contextTooLongCanonicalLineRe().MatchString(answer) || inlineMediaBudgetCanonicalLineRe().MatchString(media) ||
		unsupportedAccountModel().MatchString(answer)
}

// gateWords are the patterns' own words, in the spellings a fold or a near miss could take, and what stands around them.
var gateWords = []string{"You've hit your ", "You’ve hit your ", "you", "session limit", " limit", " · resets 4pm", "Individual ",
	"Third-party ", "quota reached", "QUOTA REACHED", "RESOURCE_EXHAUSTED (code 429): ", "⚠️ ", "⚠ ", "Prompt is too long",
	"prompt iſ too long", "PROMPT IS TOO LONG", " · automatic compaction failed", ": no summary", " (timeout)", ".", "mediaResolve: ",
	"MEDIARESOLVE:", "mediareſolve: ", "pre-invocation hook: x: ", "resolving message[3] media: ", "request inline media budget exceeded",
	"Request Inline Media Budget Exceeded", "inline media budget exceeded", "request media exceeds limit", " 25165824", "API Error: ",
	"API 错误：", "The '", "the '", "gpt-5", "' model is not supported when using ", "Codex", " ", "\n", "\t", "\r", "K", "ſ", "M", "p", "r", "'"} // i18n-ignore: hub notice prefix

// Whatever the patterns' words are joined into, in either case and between other text, a classifier answers as its
// pattern alone does: the literal looked for first never drops a line the pattern takes.
func TestClassifierGatesNeverDropAMatch(t *testing.T) {
	trimmed := strings.TrimSpace
	rapid.Check(t, func(t *rapid.T) {
		parts := rapid.SliceOfN(rapid.OneOf(rapid.SampledFrom(gateWords), rapid.StringN(0, 6, 24)), 0, 8).Draw(t, "parts")
		s := strings.Join(parts, "")
		switch rapid.IntRange(0, 3).Draw(t, "case") {
		case 1:
			s = strings.ToUpper(s)
		case 2:
			s = strings.ToLower(s)
		}
		for name, c := range map[string][2]func(string) bool{
			"CutOff": {CutOff, cutOffByPatterns},
			"UsageLimitText": {UsageLimitText, func(s string) bool {
				return usageLimitLine().MatchString(trimmed(s)) || GatewayQuotaText(s) || agyQuotaLine().MatchString(trimmed(s))
			}},
			"AgyQuotaText":                {AgyQuotaText, func(s string) bool { return agyQuotaLine().MatchString(trimmed(s)) }},
			"ContextTooLongCanonicalLine": {ContextTooLongCanonicalLine, func(s string) bool { return contextTooLongCanonicalLineRe().MatchString(trimmed(s)) }},
			"InlineMediaBudgetErrorText":  {InlineMediaBudgetErrorText, func(s string) bool { return inlineMediaBudgetRe().MatchString(trimmed(s)) }},
		} {
			if got, want := c[0](s), c[1](s); got != want {
				t.Fatalf("%s(%q) = %v, its pattern says %v", name, s, got, want)
			}
		}
	})
}

// The checks by first letter read one byte, so the letters must fold only to their ASCII capitals: a pattern under (?i)
// takes every rune of a letter's fold orbit ("s" is also U+017F).
func TestGateLettersFoldWithinASCII(t *testing.T) {
	for _, r := range "prmedia" {
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if f >= 0x80 {
				t.Errorf("%q folds to %q, which a byte check misses", r, f)
			}
		}
	}
}
