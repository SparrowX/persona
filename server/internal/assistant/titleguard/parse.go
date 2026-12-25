package titleguard

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// Kinds are the kinds a title model picks from ("MMDD | kind | topic").
var Kinds = []string{"功能", "设计", "修复", "优化", "发布", "探索", "文档", "研究", kindReview, "定时"} // i18n-ignore: the words a title's kind is written in

const kindReview = "评审" // i18n-ignore: one of Kinds

var titleDate = lazyre.New(`^\d{4}\s*$`)

// Parse reads "kind | topic" from what the model said (one line; a date it added anyway, quotes, a full-width bar are
// tolerated). kind is "" when it isn't one of Kinds; ok when the topic is within limit too. A kind and a topic that
// are not ok are a topic that is too long.
func Parse(out string, limit Limit) (kind, topic string, ok bool) {
	line := strings.Trim(FirstLine(out), "「」\"'“”` ")                                    // i18n-ignore: quotes around the model's reply
	parts := strings.FieldsFunc(line, func(r rune) bool { return r == '|' || r == '｜' }) // i18n-ignore: the format's full-width bar
	for len(parts) > 2 && titleDate.MatchString(strings.TrimSpace(parts[0])) {
		parts = parts[1:]
	}
	if len(parts) != 2 {
		return "", "", false
	}
	kind = strings.TrimSpace(parts[0])
	if !slices.Contains(Kinds, kind) {
		kind = ""
	}
	topic = strings.Trim(strings.Join(strings.Fields(parts[1]), " "), "「」\"'“”。.，, ") // i18n-ignore: punctuation around the topic
	topic = stripKindEcho(kind, topic)
	return kind, topic, kind != "" && topic != "" && limit.Count(topic) <= limit.max
}

var kindEchoPrefix = map[string]*lazyre.Regexp{
	"修复":       lazyre.New(`(?i)^(?:修复|修正|(?:fix|fixing|bugfix)\b)[\s:：-]*`),            // i18n-ignore: a title kind and the words the model echoes
	"研究":       lazyre.New(`(?i)^(?:研究|调研|調査|(?:research|investigate)\b)[\s:：-]*`),      // i18n-ignore: as above
	kindReview: lazyre.New(`(?i)^(?:代码评审|评审|レビュー|(?:code review|review|CR)\b)[\s:：-]*`), // i18n-ignore: as above
}

// i18n-ignore: the words the model echoes after a review title's topic.
var reviewEchoSuffix = lazyre.New(`(?i)(?:\b(?:code review|review|CR)|代码评审|评审|レビュー)$`)

// Strip recognizable action words at the edges only. Keep words that name real subjects, such as CRLF.
func stripKindEcho(kind, topic string) string {
	if prefix := kindEchoPrefix[kind]; prefix != nil {
		// These prefixes are part of the subject's name.
		if !strings.HasPrefix(topic, "研究院") && !strings.HasPrefix(topic, "研究所") && // i18n-ignore: subjects' names
			!strings.HasPrefix(topic, "研究生") && !strings.HasPrefix(topic, "修复器") && !strings.HasPrefix(topic, "评审员") { // i18n-ignore: as above
			topic = prefix.ReplaceAllString(topic, "")
		}
	}
	if kind == kindReview {
		topic = reviewEchoSuffix.ReplaceAllString(topic, "")
	}
	return strings.TrimSpace(topic)
}
