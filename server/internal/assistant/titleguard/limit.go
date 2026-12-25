package titleguard

import (
	"strings"
	"unicode"

	"golang.org/x/text/width"

	"github.com/nwverse/persona/server/internal/i18n"
)

// Limit is how long a title's topic may be in one language.
type Limit struct {
	max int // characters
	// halfNarrow counts a narrow character (a letter, a digit, a space) as half of one, as wide as it shows next to a
	// Chinese character: an identifier in a Chinese topic does not use up its room (#40500).
	halfNarrow bool
}

// TopicLimit is the limit for a topic in the user's language: 14 characters in Chinese (and when the hub says no
// language), more where a word takes more characters.
func TopicLimit(locale string) Limit {
	switch l := i18n.Lang(locale); {
	case !i18n.Valid(l) || l == i18n.ZhHans:
		return Limit{max: MaxTopic, halfNarrow: true}
	case l == i18n.Ja:
		return Limit{max: 20}
	default:
		return Limit{max: 32}
	}
}

// Max is how many characters a topic may have.
func (l Limit) Max() int { return l.max }

// Count is the length of s in the limit's characters, a half rounded up: s fits when it is at most Max.
func (l Limit) Count(s string) int { return (l.halves([]rune(s)) + 1) / 2 }

func (l Limit) halves(rs []rune) int {
	n := 0
	for _, r := range rs {
		n += l.half(r)
	}
	return n
}

// half is r's length in half characters.
func (l Limit) half(r rune) int {
	if l.halfNarrow && !isWide(r) {
		return 1
	}
	return 2
}

// isWide: r takes two columns. A character of ambiguous width (“, …, Greek) counts as narrow.
func isWide(r rune) bool {
	k := width.LookupRune(r).Kind()
	return k == width.EastAsianWide || k == width.EastAsianFullwidth
}

const cutMark = '…'

// Cut shortens s, one line, to the limit and marks the cut with "…". A cut that falls inside an identifier or another
// run of narrow characters goes back to its start when half the room or more stays used; a longer run is cut between
// its words, and only a single word that long is split.
func (l Limit) Cut(s string) string {
	if l.Count(s) <= l.max {
		return s
	}
	rs := []rune(s)
	room := 2*l.max - l.half(cutMark)
	end := 0
	for used := l.half(rs[0]); used <= room; used += l.half(rs[end]) {
		end++
	}
	run := end
	for run > 0 && inRun(rs[run-1]) && inRun(rs[run]) {
		run--
	}
	word := end
	for word > run && inWord(rs[word-1]) && inWord(rs[word]) {
		word--
	}
	if run < end && l.halves(rs[:run]) >= room/2 {
		end = run
	} else if word > run {
		end = word
	}
	kept := string(rs[:end])
	// Not "/": a link cut after its scheme still reads as one (agentnaming's codexTitleFragment).
	if t := strings.TrimRight(kept, " -_.,:;，、：；"); t != "" { // i18n-ignore: punctuation left at the cut
		kept = t
	}
	return kept + string(cutMark)
}

func inRun(r rune) bool { return !unicode.IsSpace(r) && !isWide(r) }

func inWord(r rune) bool { return (unicode.IsLetter(r) || unicode.IsDigit(r)) && !isWide(r) }
