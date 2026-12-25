package titleguard

import (
	"strings"
	"testing"
	"unicode/utf8"

	"pgregory.net/rapid"
)

var (
	zh = Limit{max: 14, halfNarrow: true}
	ja = Limit{max: 20}
	en = Limit{max: 32}
)

func TestParse(t *testing.T) {
	for _, c := range []struct {
		out, kind, topic string
		ok               bool
	}{
		{"修复 | 搜索框和顶栏重叠", "修复", "搜索框和顶栏重叠", true},
		{"  \n「研究｜竞品定价」\n", "研究", "竞品定价", true},
		{"1101 | 发布 | 周五灰度安排。", "发布", "周五灰度安排", true}, // a date it added anyway, a full stop
		{"闲聊 | 周末去哪", "", "周末去哪", false},              // not a kind
		{"修复 | 搜索框在搜索时和顶栏重叠而且键盘弹起后错位", "修复", "搜索框在搜索时和顶栏重叠而且键盘弹起后错位", false},
		{"修复搜索框", "", "", false},
		{"", "", "", false},
		{"探索 | 飞书 order_sync 报警", "探索", "飞书 order_sync 报警", true}, // 16 characters, 20 columns (#40500)
	} {
		kind, topic, ok := Parse(c.out, zh)
		if kind != c.kind || topic != c.topic || ok != c.ok {
			t.Errorf("Parse(%q) = %q %q %v", c.out, kind, topic, ok)
		}
	}
}

func TestTopicLimit(t *testing.T) {
	for locale, want := range map[string]Limit{"": zh, "xx": zh, "zh-Hans": zh, "ja": ja, "en": en} {
		if got := TopicLimit(locale); got != want {
			t.Errorf("TopicLimit(%q) = %+v, want %+v", locale, got, want)
		}
	}
	for _, c := range []struct {
		limit Limit
		topic string
		count int
	}{
		{zh, strings.Repeat("字", 14), 14},
		{zh, strings.Repeat("字", 15), 15},
		{zh, strings.Repeat("a", 28), 14},
		{zh, strings.Repeat("a", 29), 15}, // half a character over is over
		{zh, "飞书 order_sync 报警", 10},
		{zh, "飞飞飞飞飞飞飞 飞 飞飞飞飞飞", 14}, // rapid's smallest topic the character count refused
		{zh, "ＡＢ，。한글🙂", 7},          // full-width letters and punctuation, Hangul, emoji
		{ja, strings.Repeat("あ", 20), 20},
		{ja, strings.Repeat("a", 21), 21},
		{en, strings.Repeat("a", 32), 32},
		{en, strings.Repeat("字", 32), 32}, // a Chinese topic under an English interface keeps its room
		{en, strings.Repeat("a", 33), 33},
	} {
		if got := c.limit.Count(c.topic); got != c.count {
			t.Errorf("%+v.Count(%q) = %d, want %d", c.limit, c.topic, got, c.count)
		}
		if _, _, ok := Parse("功能 | "+c.topic, c.limit); ok != (c.count <= c.limit.max) {
			t.Errorf("%+v: %q accepted: %v", c.limit, c.topic, ok)
		}
	}
}

func TestLimitCut(t *testing.T) {
	for _, c := range []struct {
		limit    Limit
		in, want string
	}{
		{zh, "飞书 order_sync 报警", "飞书 order_sync 报警"},
		{zh, "飞飞飞飞飞飞飞飞飞飞 飞飞 飞", "飞飞飞飞飞飞飞飞飞飞 飞飞 飞"}, // and the smallest it cut though it fits
		{zh, "搜索框在搜索时和顶栏重叠而且键盘", "搜索框在搜索时和顶栏重叠而…"},
		{zh, "飞书通知漏收 order_sync_worker 报警", "飞书通知漏收…"},
		{zh, "今天的飞书群没有收到 order_sync 报警", "今天的飞书群没有收到…"},                     // not "order_…"
		{zh, "飞书 payment_service_gateway_alerts 报警", "飞书 payment_service…"}, // the identifier is most of the topic
		{zh, "飞书 getPaymentServiceGatewayAlerts 报警", "飞书 getPaymentServiceGatew…"},
		{zh, "打开 https://averyveryverylongexample.com", "打开 https://…"}, // still reads as a link
		{zh, strings.Repeat("-", 40), strings.Repeat("-", 27) + "…"},    // nothing but separators
		{ja, "検索欄と上部バーが重なって入力できない不具合", "検索欄と上部バーが重なって入力できない…"},
		{en, "Search bar overlaps the top navigation bar", "Search bar overlaps the top…"},
		{en, "Déboguer la synchronisation réseau", "Déboguer la synchronisation…"},
	} {
		if got := c.limit.Cut(c.in); got != c.want {
			t.Errorf("Cut(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// topicAlphabet is the tests' own table of what is wide: the expected values never ask the code under test.
var topicAlphabet = []struct {
	chars string
	wide  bool
}{
	{"飞书报警搜索框和顶栏", true}, {"のバー検索", true}, {"한글", true}, {"（：ＡＢ", true}, {"🙂🚀", true},
	{"abcxyzABC", false}, {"0129", false}, {"_-/#+", false}, {"éßжд", false},
}

type topicChar struct {
	r    rune
	wide bool
}

func (c topicChar) word() bool { return strings.ContainsRune("abcxyzABC0129éßжд", c.r) }
func (c topicChar) run() bool  { return !c.wide && c.r != ' ' }

// halves is the model's length: a character is two halves, a narrow one is one in Chinese.
func halves(l Limit, topic []topicChar) int {
	n := 0
	for _, c := range topic {
		n += 2
		if l.halfNarrow && !c.wide {
			n--
		}
	}
	return n
}

func topicText(topic []topicChar) string {
	var b strings.Builder
	for _, c := range topic {
		b.WriteRune(c.r)
	}
	return b.String()
}

// drawTopic is a topic of runs of one kind of character, some with a space between, as a model would write it.
func drawTopic(t *rapid.T) []topicChar {
	var topic []topicChar
	for i := range rapid.IntRange(1, 9).Draw(t, "runs") {
		if i > 0 && rapid.Bool().Draw(t, "space") {
			topic = append(topic, topicChar{r: ' '})
		}
		a := rapid.SampledFrom(topicAlphabet).Draw(t, "alphabet")
		for range rapid.IntRange(1, 9).Draw(t, "length") {
			topic = append(topic, topicChar{rapid.SampledFrom([]rune(a.chars)).Draw(t, "char"), a.wide})
		}
	}
	return topic
}

func drawLimit(t *rapid.T) Limit { return rapid.SampledFrom([]Limit{zh, ja, en}).Draw(t, "limit") }

// A topic is accepted exactly when the model says it fits, and every topic the old rule took (as many characters as
// the limit, whatever their width) still is.
func TestParseLengthProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		limit, topic := drawLimit(t), drawTopic(t)
		text := topicText(topic)
		_, got, ok := Parse("功能 | "+text, limit)
		if got != text {
			t.Fatalf("read %q as %q", text, got)
		}
		if want := halves(limit, topic) <= 2*limit.max; ok != want {
			t.Fatalf("%+v: %q accepted: %v, want %v", limit, text, ok, want)
		}
		if utf8.RuneCountInString(text) <= limit.max && !ok {
			t.Fatalf("%+v: %q passed before", limit, text)
		}
	})
}

// A cut topic is within the limit and marked, is the start of what was cut, and splits a word only when that word
// starts its run and the run starts in the first half.
func TestLimitCutProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		limit, topic := drawLimit(t), drawTopic(t)
		text := topicText(topic)
		got := limit.Cut(text)
		if halves(limit, topic) <= 2*limit.max {
			if got != text {
				t.Fatalf("%q fits and became %q", text, got)
			}
			return
		}
		kept, marked := strings.CutSuffix(got, "…")
		n := utf8.RuneCountInString(kept)
		if !marked || n == 0 || !strings.HasPrefix(text, kept) {
			t.Fatalf("%q became %q", text, got)
		}
		mark := 2
		if limit.halfNarrow {
			mark = 1
		}
		if used := halves(limit, topic[:n]) + mark; used > 2*limit.max {
			t.Fatalf("%q is %d halves, over %d", got, used, 2*limit.max)
		}
		if !topic[n-1].word() || !topic[n].word() {
			return
		}
		start := n
		for start > 0 && topic[start-1].word() {
			start--
		}
		if start > 0 && topic[start-1].run() {
			t.Fatalf("%q became %q: split a word of a longer run", text, got)
		}
		if before := halves(limit, topic[:start]); before >= (2*limit.max-mark)/2 {
			t.Fatalf("%q became %q: split a word that starts past half the room", text, got)
		}
	})
}
