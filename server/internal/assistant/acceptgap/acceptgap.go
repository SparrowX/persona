// Package acceptgap holds the text matching a supervisor's deferred-scope hand-off is checked with (#28924): whether
// the deferred scope, the linked follow-up's title and notes, and an outstanding acceptance gap or its done_when
// criterion name the same work. It is pure: the assistant's review flow supplies the texts and decides what a match
// allows.
//
//persona:layer library
package acceptgap

import (
	"strings"
	"unicode"

	"github.com/nwverse/persona/server/internal/textfmt"
)

// Covers reports whether the supervisor named a gap (its text, and its current done_when criterion when it has one)
// through the deferred scope, linked to the follow-up followUpID. followUp is that follow-up's parts (FollowUpParts),
// nil when it is not known. An ID alone never covers a gap, and the no-follow-up rationale path is deliberately
// unchanged: it still has to quote the exact unstable gap text.
func Covers(scope, followUpID string, followUp []string, gapText, gapCriterion string) bool {
	if followUpID == "" || strings.TrimSpace(scope) == "" {
		return false
	}
	// Preserve the original exact, case-insensitive one-line behavior.
	if strings.Contains(strings.ToLower(textfmt.OneLine(scope)), strings.ToLower(textfmt.OneLine(gapText))) {
		return true
	}
	if gapCriterion != "" && Mentions(scope, gapCriterion) {
		return true
	}
	for _, part := range followUp {
		if !Correspond(scope, part) {
			continue
		}
		if Correspond(gapText, part) || gapCriterion != "" && Correspond(gapCriterion, part) {
			return true
		}
	}
	return false
}

// StableCriterion only adopts a criterion from the current ledger. A caller cannot make arbitrary evidence easier to
// defer by renaming its check.
func StableCriterion(criterion string, doneWhen []string) string {
	key := NormalizedWords(criterion)
	if key == "" {
		return ""
	}
	for _, current := range doneWhen {
		if NormalizedWords(current) == key {
			return current
		}
	}
	return ""
}

// Mentions is a normalized phrase test. Punctuation and spacing may differ, but a short Latin word must match on a
// token boundary.
func Mentions(text, phrase string) bool {
	haystack := NormalizedWords(text)
	needle := NormalizedWords(phrase)
	if haystack == "" || needle == "" {
		return false
	}
	for start := 0; ; {
		at := strings.Index(haystack[start:], needle)
		if at < 0 {
			return false
		}
		at += start
		end := at + len(needle)
		beforeOK := at == 0 || !asciiWord(haystack[at-1]) || !asciiWord(needle[0])
		afterOK := end == len(haystack) || !asciiWord(haystack[end]) || !asciiWord(needle[len(needle)-1])
		if beforeOK && afterOK {
			return true
		}
		start = at + 1
		if start >= len(haystack) {
			return false
		}
	}
}

func asciiWord(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= '0' && b <= '9'
}

// NormalizedWords is text lowercased, with every run of characters that are neither letters nor numbers made one
// space, trimmed.
func NormalizedWords(text string) string {
	var b strings.Builder
	space := false
	flushSpace := func() {
		if space && b.Len() > 0 {
			b.WriteByte(' ')
			space = false
		}
	}
	for _, r := range strings.ToLower(text) {
		switch {
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			flushSpace()
			b.WriteRune(r)
		default:
			space = true
		}
	}
	return strings.TrimSpace(b.String())
}

// Correspond accepts the same normalized text or substantial overlap of distinctive tokens. At least two tokens must
// agree, so one shared keyword cannot connect unrelated scope, follow-up and gap prose.
func Correspond(a, b string) bool {
	na, nb := NormalizedWords(a), NormalizedWords(b)
	if na == "" || nb == "" {
		return false
	}
	if na == nb {
		return true
	}
	ta, tb := textTokens(a), textTokens(b)
	if len(ta) == 0 || len(tb) == 0 {
		return false
	}
	shared := 0
	for token := range ta {
		if _, ok := tb[token]; ok {
			shared++
		}
	}
	if shared < 2 {
		return false
	}
	small := min(len(ta), len(tb))
	if shared == small {
		// Every distinctive token of the shorter side is present. The longer side
		// may add words such as "sign-off" or "real release".
		return true
	}
	return float64(shared)/float64(small) >= 0.5
}

var genericTokens = map[string]struct{}{
	"a": {}, "an": {}, "and": {}, "are": {}, "as": {}, "at": {}, "be": {}, "by": {},
	"check": {}, "checks": {}, "complete": {}, "completed": {}, "done": {}, "evidence": {},
	"for": {}, "from": {}, "in": {}, "into": {}, "is": {}, "it": {}, "missing": {},
	"not": {}, "of": {}, "on": {}, "or": {}, "pending": {}, "remaining": {}, "report": {},
	"still": {}, "task": {}, "tasks": {}, "that": {}, "the": {}, "this": {}, "to": {},
	"up": {}, "waiting": {}, "when": {}, "with": {}, "work": {},
}

func textTokens(text string) map[string]struct{} {
	tokens := map[string]struct{}{}
	var latin strings.Builder
	flushLatin := func() {
		word := latin.String()
		if len(word) >= 2 {
			if _, generic := genericTokens[word]; !generic {
				tokens[word] = struct{}{}
			}
		}
		latin.Reset()
	}
	var cjk []rune
	flushCJK := func() {
		if len(cjk) == 1 {
			tokens[string(cjk)] = struct{}{}
		}
		for i := 0; i+1 < len(cjk); i++ {
			tokens[string(cjk[i:i+2])] = struct{}{}
		}
		cjk = nil
	}
	for _, r := range strings.ToLower(text) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			flushCJK()
			latin.WriteRune(r)
		case unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r):
			flushLatin()
			cjk = append(cjk, r)
		default:
			flushLatin()
			flushCJK()
		}
	}
	flushLatin()
	flushCJK()
	return tokens
}

// FollowUpParts are a follow-up to-do's title and the statements of its notes, each compared with the deferred scope.
func FollowUpParts(title, notes string) []string {
	parts := []string{}
	if strings.TrimSpace(title) != "" {
		parts = append(parts, title)
	}
	for _, line := range strings.FieldsFunc(notes, func(r rune) bool {
		return r == '\n' || r == '\r' || r == ';' || r == '；' || r == '.' || r == '。' || r == '!' || r == '！' || r == '?' || r == '？'
	}) {
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "-*#0123456789.)、 ")) // i18n-ignore: list markers matched in the notes
		if line != "" {
			parts = append(parts, line)
		}
	}
	return parts
}
