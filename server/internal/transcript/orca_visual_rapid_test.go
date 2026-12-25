package transcript

import (
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// rapidReply is a reply put together from parts, with what a reader of Orca's rules would say of each line while writing
// it: which lines ask for a page, and which page. The code under test is not asked.
type rapidReply struct {
	lines []string
	pages map[int]VisualizationRef // by line
	code  bool                     // a code block was opened and never closed: every later line is code
}

func (r *rapidReply) add(lines ...string) { r.lines = append(r.lines, lines...) }

// rapidPageName is a file name Orca takes: parts of letters (of several scripts), digits, "_" and "-" joined by single dots.
func rapidPageName(t *rapid.T) string {
	part := rapid.StringMatching(`[a-zA-Z0-9é延ü][a-zA-Z0-9_é遅ü-]{0,12}`)
	parts := rapid.SliceOfN(part, 1, 3).Filter(func(parts []string) bool {
		return !slices.Contains(strings.Fields("con prn aux nul com0 com1 com2 com3 com4 com5 com6 com7 com8 com9 lpt0 lpt1 lpt2 lpt3 lpt4 lpt5 lpt6 lpt7 lpt8 lpt9"),
			strings.ToLower(parts[0]))
	}).Draw(t, "name")
	return strings.Join(parts, ".") + ".html"
}

// rapidDirective is a line that asks for a page, written in one of the ways Orca allows, and the page.
func rapidDirective(t *rapid.T) (string, VisualizationRef) {
	ref := VisualizationRef{Path: rapidPageName(t)}
	attrs := []string{`file="` + ref.Path + `"`}
	if rapid.Bool().Draw(t, "titled") {
		title := rapid.StringMatching(`[a-zA-Z0-9 .,:;}{()'<>&/é延🙂-]{0,40}`).Draw(t, "title")
		attrs, ref.Title = append(attrs, `title="`+title+`"`), strings.TrimSpace(title)
	}
	if rapid.Bool().Draw(t, "newer") { // an attribute a later Orca may add
		attrs = append(attrs, `size="`+rapid.StringMatching(`[a-z0-9 ]{0,8}`).Draw(t, "size")+`"`)
	}
	attrs = rapid.Permutation(attrs).Draw(t, "order")
	gap := rapid.SampledFrom([]string{" ", "  ", "\t", " \t "})
	line := strings.Repeat(" ", rapid.IntRange(0, 3).Draw(t, "indent")) + "::orca-visual{" + rapid.SampledFrom([]string{"", " ", "\t"}).Draw(t, "in")
	for i, attr := range attrs {
		if i > 0 {
			line += gap.Draw(t, "gap")
		}
		line += attr
	}
	return line + rapid.SampledFrom([]string{"", " "}).Draw(t, "out") + "}" + rapid.SampledFrom([]string{"", " ", " \t"}).Draw(t, "after"), ref
}

// rapidSpoiled is a line that looks like one and is none: each way breaks one of Orca's rules.
func rapidSpoiled(t *rapid.T) string {
	name := rapidPageName(t)
	stem := strings.TrimSuffix(name, ".html")
	return rapid.SampledFrom([]string{
		`::orca-visual{file="/tmp/` + name + `"}`, `::orca-visual{file="../` + name + `"}`, `::orca-visual{file="a/` + name + `"}`,
		`::orca-visual{file="C:\` + name + `"}`, `::orca-visual{file="` + stem + `..html"}`, `::orca-visual{file=".` + name + `"}`,
		`::orca-visual{file="` + stem + `.HTML"}`, `::orca-visual{file="` + stem + `.svg"}`, `::orca-visual{file="` + stem + ` .html"}`,
		`::orca-visual{file="%2e%2e%2f` + name + `"}`, `::orca-visual{file="` + strings.Repeat("a", 124) + `.html"}`,
		`::orca-visual{file=` + name + `}`, `::orca-visual{file='` + name + `'}`, `::orca-visual{title="` + stem + `"}`, `::orca-visual{}`,
		`::orca-visual{file="` + name + `" file="` + name + `"}`, `::orca-visual{file="` + name + `"title="a"}`,
		`::orca-visual{file="` + name + `" title="` + strings.Repeat("b", 121) + `"}`, `::orca-visual{file="` + name + `" title="a\"b"}`,
		`::orca-visual{file="` + name + `"`, `::orca-visual{file="` + name + `"} here`, `See ::orca-visual{file="` + name + `"}`,
		`    ::orca-visual{file="` + name + `"}`, "\t" + `::orca-visual{file="` + name + `"}`, `> ::orca-visual{file="` + name + `"}`,
		`- ::orca-visual{file="` + name + `"}`, `::Orca-visual{file="` + name + `"}`, `:: orca-visual{file="` + name + `"}`,
	}).Draw(t, "spoiled")
}

func rapidOrcaReply(t *rapid.T) rapidReply {
	r := rapidReply{pages: map[int]VisualizationRef{}}
	prose := rapid.StringMatching(`[a-zA-Z0-9 ,.!?*#|>_é延🙂}{"-]{0,60}`)
	count, kind := rapid.IntRange(0, 14), rapid.IntRange(0, 7)
	if rapid.IntRange(0, 4).Draw(t, "many pages") == 0 { // more than Orca shows
		count, kind = rapid.IntRange(10, 16), rapid.IntRange(0, 3)
	}
	for range count.Draw(t, "parts") {
		switch kind.Draw(t, "part") {
		case 0, 1, 2:
			line, ref := rapidDirective(t)
			if !r.code {
				r.pages[len(r.lines)] = ref
			}
			r.add(line)
		case 3:
			for range rapid.IntRange(1, 4).Draw(t, "spoiled ones") {
				r.add(rapidSpoiled(t))
			}
		case 4: // an example in a code block, with a shorter fence inside that does not end it
			if r.code { // a fence in here could end the block that is open
				continue
			}
			fence := rapid.SampledFrom([]string{"```", "````", "~~~", "~~~~~"}).Draw(t, "fence")
			line, _ := rapidDirective(t)
			r.add(fence+rapid.SampledFrom([]string{"", "html"}).Draw(t, "language"), line, fence[:len(fence)-1], prose.Draw(t, "code"), fence)
		case 5:
			if rapid.IntRange(0, 5).Draw(t, "open") == 0 && !r.code {
				r.add("```")
				r.code = true
			}
		default:
			r.add(prose.Draw(t, "prose"))
		}
		if rapid.Bool().Draw(t, "blank") {
			r.add("")
		}
	}
	return r
}

func filledLines(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if line = strings.TrimRight(line, " \t\r"); strings.TrimSpace(line) != "" {
			out = append(out, line)
		}
	}
	return out
}

// A reply of an Orca chat, whatever is in it:
//   - the pages found are the ones its lines ask for, in their order, the first eight of them, and nothing else is one;
//   - every other line stays, as it was written and in its order; without a page the reply comes back byte for byte;
//   - the transcript gives the words first and then the pages, each an item of its own at the reply's place;
//   - written anywhere but in an Orca chat the same reply is only words.
func TestRapidOrcaReplyKeepsItsWordsAndPages(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		reply := rapidOrcaReply(t)
		text := strings.Join(reply.lines, rapid.SampledFrom([]string{"\n", "\r\n"}).Draw(t, "newline"))
		var pages []VisualizationRef
		var words []string
		for i, line := range reply.lines {
			if ref, ok := reply.pages[i]; ok && len(pages) < 8 {
				pages = append(pages, ref)
			} else if strings.TrimSpace(line) != "" {
				words = append(words, strings.TrimRight(line, " \t\r"))
			}
		}

		prose, found := splitVisualizations(text, true)
		if !slices.Equal(found, pages) {
			t.Fatalf("pages %+v\nwant  %+v\nin %q", found, pages, text)
		}
		if got := filledLines(prose); !slices.Equal(got, words) {
			t.Fatalf("words %q\nwant  %q\nof %q", got, words, text)
		}
		if len(pages) == 0 && prose != text {
			t.Fatalf("a reply without a page changed: %q\nfrom %q", prose, text)
		}
		if len(reply.pages) <= 8 {
			if again, more := splitVisualizations(prose, true); again != prose || len(more) > 0 {
				t.Fatalf("a second look finds more: %q %+v", again, more)
			}
		}

		if strings.TrimSpace(text) == "" {
			return // no reply: the parser has a line only for words
		}
		items := ParseLine(7, replyWrittenThrough("orca", text), &Meta{})
		if prose != "" || len(pages) == 0 {
			if len(items) == 0 || items[0].Kind != proto.KindText || items[0].Text != prose {
				t.Fatalf("the words of %q: %+v", text, items)
			}
			items = items[1:]
		}
		ids := map[string]bool{}
		for i, it := range items {
			if i >= len(pages) || it.Kind != proto.KindVisualization || it.Seq != 7 || ids[it.ID] || it.Visualization == nil ||
				it.Visualization.Path != pages[i].Path || it.Visualization.Title != pages[i].Title {
				t.Fatalf("item %d: %+v, want page %+v", i, it, pages)
			}
			ids[it.ID] = true
		}
		if len(items) != len(pages) {
			t.Fatalf("%d pages, want %d", len(items), len(pages))
		}
		if plain := ParseLine(7, replyWrittenThrough("cli", text), &Meta{}); len(plain) != 1 || plain[0].Text != text {
			t.Fatalf("outside Orca: %+v", plain)
		}
	})
}

// Any line at all, made of the pieces such lines are made of: what is taken for a page was written out in the line, as a
// name alone.
func TestRapidOrcaVisualIsOnlyWhatTheLineSays(t *testing.T) {
	piece := rapid.SampledFrom([]string{"::orca-visual{", "::persona-visual{", "}", `file=`, `title=`, `mode=`, `"`, `'`, " ", "\t", "a.html", "b.HTML",
		"..", ".", "/", `\`, "C:", "%2e", "．．", "con", "html", "é", "延", "\u202e", "\x00", "\x07", "\u2028", "🙂", "=", "x"})
	rapid.Check(t, func(t *rapid.T) {
		var line string
		if rapid.Bool().Draw(t, "good at first") { // with a few things put in or taken out
			good, _ := rapidDirective(t)
			runes := []rune(good)
			for range rapid.IntRange(1, 3).Draw(t, "changes") {
				at := rapid.IntRange(0, len(runes)).Draw(t, "at")
				end := min(at+rapid.IntRange(0, 2).Draw(t, "less"), len(runes))
				runes = slices.Concat(runes[:at], []rune(piece.Draw(t, "more")), runes[end:])
			}
			line = string(runes)
		} else {
			line = strings.Join(rapid.SliceOfN(piece, 0, 24).Draw(t, "line"), "")
		}
		ref, ok := orcaVisualOf(line)
		if !ok {
			if ref != (VisualizationRef{}) {
				t.Fatalf("%q is refused with %+v", line, ref)
			}
			return
		}
		if !strings.Contains(line, `file="`+ref.Path+`"`) || ref.Title != "" && !strings.Contains(line, ref.Title) || ref.Mode != "" {
			t.Fatalf("%q does not say %+v", line, ref)
		}
		if name, ok := OrcaVisualFile(ref.Path); !ok || name != ref.Path {
			t.Fatalf("%q would not be asked for", ref.Path)
		}
	})
}

// A name that is asked for is a file of the chat's own folder and of no other, in the way of any system: put behind a
// folder it stays directly in it, and nothing in it could be read as another name.
func TestRapidOrcaVisualFileStaysInItsFolder(t *testing.T) {
	piece := rapid.SampledFrom([]string{"a", "chart", "..", ".", "/", "//", `\`, "C:", "~", "%2e%2e%2f", "%", "．．", "／", "file://", "con", "nul", "com1", "lpt¹",
		".html", ".HTML", ".htm", ".svg", " ", "\x00", "\n", "\u202e", "\u200b", "é", "e\u0301", "延迟", "-", "_", "?", "#", ":", "*"})
	rapid.Check(t, func(t *rapid.T) {
		var raw string
		if rapid.IntRange(0, 3).Draw(t, "how") > 0 { // a good name with one thing in it that may spoil it
			good := []rune(rapidPageName(t))
			at := rapid.IntRange(0, len(good)).Draw(t, "at")
			raw = string(good[:at]) + piece.Draw(t, "thing") + string(good[at:])
		} else {
			raw = strings.Join(rapid.SliceOfN(piece, 0, 8).Draw(t, "raw"), "") + rapid.SampledFrom([]string{"", ".html"}).Draw(t, "ending")
		}
		name, ok := OrcaVisualFile(raw)
		if !ok {
			if name != "" {
				t.Fatalf("%q is refused with %q", raw, name)
			}
			return
		}
		const folder = "/home/example/chat"
		switch {
		case name != raw:
			t.Fatalf("%q became %q", raw, name)
		case path.Dir(path.Join(folder, name)) != folder || path.Base(name) != name:
			t.Fatalf("%q leaves its folder", name)
		case strings.ContainsAny(name, "/\\:%?#*\"'<>| \x00\n\r\t~") || strings.Contains(name, ".."):
			t.Fatalf("%q has more than a name in it", name)
		case !strings.HasSuffix(name, ".html") || strings.HasPrefix(name, ".") || len([]rune(name)) > 128:
			t.Fatalf("%q is no page", name)
		case strings.ContainsAny(name, "\u202e\u200b．／"):
			t.Fatalf("%q reads as another name", name)
		}
	})
}
