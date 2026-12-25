package transcript

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func replyWrittenThrough(entrypoint, text string) []byte {
	content, _ := json.Marshal([]map[string]string{{"type": "text", "text": text}})
	return []byte(`{"type":"assistant","uuid":"r1","sessionId":"s1","entrypoint":"` + entrypoint +
		`","timestamp":"2026-12-24T09:00:00Z","message":{"id":"m1","role":"assistant","stop_reason":"end_turn","content":` + string(content) + `}}`)
}

const orcaVisualLine = `::orca-visual{file="latency-by-region.html" title="Latency by region"}`

// An agent in an Orca chat names a page of the chat's folder on a line of its reply: it becomes a visualization item,
// and neither the reply nor what previews and notifications quote of it shows the line.
func TestClaudeReplyInAnOrcaChatShowsItsVisual(t *testing.T) {
	var meta Meta
	items := ParseLine(3, replyWrittenThrough("orca", "Europe is slow:\n\n"+orcaVisualLine+"\n\nThe rest is fine."), &meta)
	if len(items) != 2 {
		t.Fatalf("items = %+v", items)
	}
	reply, visual := items[0], items[1]
	if reply.Kind != proto.KindText || reply.ID != "r1#0" || reply.Text != "Europe is slow:\n\nThe rest is fine." {
		t.Fatalf("reply = %+v", reply)
	}
	want := proto.Visualization{Path: "latency-by-region.html", Title: "Latency by region"}
	if visual.Kind != proto.KindVisualization || visual.ID == reply.ID || visual.Visualization == nil || *visual.Visualization != want {
		t.Fatalf("visual = %+v", visual)
	}
	if meta.LastText != reply.Text {
		t.Fatalf("last words = %q", meta.LastText)
	}
}

// A reply that is a page alone is quoted by the page's title, not by what was said before it.
func TestReplyOfAVisualAloneIsQuotedByItsTitle(t *testing.T) {
	claude := Meta{LastText: "Let me draw it."}
	items := ParseLine(3, replyWrittenThrough("orca", orcaVisualLine), &claude)
	if len(items) != 1 || items[0].Kind != proto.KindVisualization || claude.LastText != "Latency by region" {
		t.Errorf("Claude: last words %q, items %+v", claude.LastText, items)
	}
	codex := Meta{Codex: true, LastText: "Let me draw it."}
	ParseLine(3, []byte(codexAgentMessageLine("a1", `::orca-visual{file="latency.html"}`)), &codex)
	if codex.LastText != "latency.html" {
		t.Errorf("Codex: last words %q", codex.LastText)
	}
}

// The line means something only where Orca ran the agent, which Claude Code writes on every line. A session that only
// talks about it, or a transcript of another program, keeps what was written.
func TestClaudeReplyOutsideOrcaKeepsTheVisualLine(t *testing.T) {
	for _, entrypoint := range []string{"cli", "sdk-ts", "claude-desktop", ""} {
		items := ParseLine(1, replyWrittenThrough(entrypoint, "It writes this line:\n\n"+orcaVisualLine), &Meta{})
		if len(items) != 1 || items[0].Kind != proto.KindText || !strings.Contains(items[0].Text, orcaVisualLine) {
			t.Errorf("entrypoint %q: %+v", entrypoint, items)
		}
	}
}

func TestCodexReplyInAnOrcaChatShowsItsVisual(t *testing.T) {
	items := ParseLine(2, []byte(codexAgentMessageLine("a1", "Here it is.\n"+orcaVisualLine)), &Meta{Codex: true})
	if len(items) != 2 || items[0].Text != "Here it is." || items[1].Kind != proto.KindVisualization {
		t.Fatalf("items = %+v", items)
	}
	if got := items[1].Visualization; got == nil || got.Path != "latency-by-region.html" || got.Title != "Latency by region" {
		t.Fatalf("visual = %+v", got)
	}
}

// The same line twice, once read as Orca reads it and once left alone because it is an example in a code block.
func TestSplitOrcaVisualizations(t *testing.T) {
	code := "```python\ndef a():\n    pass\n\n\ndef b():\n    pass\n```"
	fenced := "~~~~\n" + orcaVisualLine + "\n~~~\nstill code\n~~~~"
	for _, tc := range []struct {
		name, in, prose string
		refs            []VisualizationRef
	}{
		{"nothing to show", "just prose", "just prose", nil},
		{"only the page", orcaVisualLine, "", []VisualizationRef{{Path: "latency-by-region.html", Title: "Latency by region"}}},
		{"no title", `::orca-visual{file="a.html"}`, "", []VisualizationRef{{Path: "a.html"}}},
		{"an empty title is none", `::orca-visual{file="a.html" title="  "}`, "", []VisualizationRef{{Path: "a.html"}}},
		{"spaces around it", "Look:\n   ::orca-visual{ file=\"a.html\"\ttitle=\"A\" }  \nDone.", "Look:\nDone.", []VisualizationRef{{Path: "a.html", Title: "A"}}},
		{"letters of other scripts", `::orca-visual{file="延迟-東京.v2.html" title="延迟"}`, "", []VisualizationRef{{Path: "延迟-東京.v2.html", Title: "延迟"}}},
		{"an attribute not known yet", `::orca-visual{file="a.html" size="wide"}`, "", []VisualizationRef{{Path: "a.html"}}},
		{"Windows line ends", "Look:\r\n\r\n::orca-visual{file=\"a.html\"}\r\n\r\nDone.\r\n", "Look:\r\n\r\nDone.", []VisualizationRef{{Path: "a.html"}}},
		{"two, in the reply's order", "One:\n\n::orca-visual{file=\"b.html\"}\n\nTwo:\n\n::orca-visual{file=\"a.html\"}\n", "One:\n\nTwo:",
			[]VisualizationRef{{Path: "b.html"}, {Path: "a.html"}}},
		{"code stays as it is", code + "\n\n" + orcaVisualLine + "\n\nDone.", code + "\n\nDone.", []VisualizationRef{{Path: "latency-by-region.html", Title: "Latency by region"}}},
		{"an example in a code block", fenced + "\n\n::orca-visual{file=\"a.html\"}", fenced, []VisualizationRef{{Path: "a.html"}}},
		{"beside Persona's own", "::persona-visual{file=\"/tmp/p.html\"}\n::orca-visual{file=\"a.html\"}", "", []VisualizationRef{{Path: "/tmp/p.html"}, {Path: "a.html"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prose, refs := splitVisualizations(tc.in, true)
			if prose != tc.prose || !slices.Equal(refs, tc.refs) {
				t.Fatalf("prose %q\nrefs  %+v\nwant  %q\n      %+v", prose, refs, tc.prose, tc.refs)
			}
		})
	}
}

func TestSplitOrcaVisualizationsKeepsWhatIsNotOne(t *testing.T) {
	for name, line := range map[string]string{
		"a path":                  `::orca-visual{file="/tmp/a.html"}`,
		"a folder":                `::orca-visual{file="charts/a.html"}`,
		"a Windows path":          `::orca-visual{file="C:\a.html"}`,
		"the parent folder":       `::orca-visual{file="..html"}`,
		"dots inside":             `::orca-visual{file="a..b.html"}`,
		"a hidden file":           `::orca-visual{file=".a.html"}`,
		"a space in the name":     `::orca-visual{file="a b.html"}`,
		"a device name":           `::orca-visual{file="con.html"}`,
		"another type":            `::orca-visual{file="a.svg"}`,
		"capital letters":         `::orca-visual{file="a.HTML"}`,
		"no file":                 `::orca-visual{title="A"}`,
		"the file twice":          `::orca-visual{file="a.html" file="b.html"}`,
		"no quotes":               `::orca-visual{file=a.html}`,
		"attributes run together": `::orca-visual{file="a.html"title="A"}`,
		"an escape":               `::orca-visual{file="a.html" title="A \"B\""}`,
		"a control character":     "::orca-visual{file=\"a.html\" title=\"A\x07\"}",
		"never closed":            `::orca-visual{file="a.html"`,
		"words after it":          `::orca-visual{file="a.html"} as you see`,
		"words before it":         `See ::orca-visual{file="a.html"}`,
		"in a quotation":          `> ::orca-visual{file="a.html"}`,
		"an indented code block":  `    ::orca-visual{file="a.html"}`,
		"a name too long":         `::orca-visual{file="` + strings.Repeat("a", 124) + `.html"}`,
		"a title too long":        `::orca-visual{file="a.html" title="` + strings.Repeat("a", 121) + `"}`,
		"a line too long":         `::orca-visual{file="a.html" note="` + strings.Repeat("a", 480) + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			in := "Look:\n\n\n" + line + "\n\n\nDone."
			if prose, refs := splitVisualizations(in, true); refs != nil || prose != in {
				t.Fatalf("prose %q, refs %+v", prose, refs)
			}
		})
	}
	longest := `::orca-visual{file="` + strings.Repeat("a", 123) + `.html" title="` + strings.Repeat("b", 120) + `"}`
	if _, refs := splitVisualizations(longest, true); len(refs) != 1 {
		t.Errorf("the longest name and title Orca takes: %+v", refs)
	}
}

// Orca shows at most eight in a reply; the ones after that stay as written.
func TestSplitOrcaVisualizationsStopsAtEight(t *testing.T) {
	var lines []string
	for i := range 10 {
		lines = append(lines, `::orca-visual{file="p`+strconv.Itoa(i)+`.html"}`)
	}
	prose, refs := splitVisualizations(strings.Join(lines, "\n"), true)
	if len(refs) != 8 || refs[7].Path != "p7.html" || prose != strings.Join(lines[8:], "\n") {
		t.Fatalf("prose %q, %d refs", prose, len(refs))
	}
}

// Only a name Orca could have taken is asked for: never a path, whatever an item says.
func TestOrcaVisualFile(t *testing.T) {
	for path, want := range map[string]bool{"a.html": true, "延迟.html": true, "/tmp/a.html": false, "../a.html": false,
		"charts/a.html": false, `C:\a.html`: false, `\\host\share\a.html`: false, "a.svg": false, "": false} {
		if name, ok := OrcaVisualFile(path); ok != want || ok && name != path {
			t.Errorf("%q: %q %v, want %v", path, name, ok, want)
		}
	}
}

// A chat read from Orca's journal: only what is in the chat's own folder can be read from there, so the pages of other tools
// keep their lines. Where only words are shown, a page is its name.
func TestOrcaVisuals(t *testing.T) {
	other := `::persona-visual{file="/home/example/a.html" title="A"}`
	in := "Look:\n\n" + orcaVisualLine + "\n\n" + other + "\n::orca-visual{file=\"a.html\"}\n\n```\n" + orcaVisualLine + "\n```"
	want := "Look:\n\n" + other + "\n\n```\n" + orcaVisualLine + "\n```"
	words, pages := OrcaVisuals(in)
	if words != want || !slices.Equal(pages, []VisualizationRef{{Path: "latency-by-region.html", Title: "Latency by region"}, {Path: "a.html"}}) {
		t.Fatalf("words %q, pages %+v", words, pages)
	}
	if got := OrcaVisualsNamed(in); got != want+"\n\nLatency by region, a.html" {
		t.Fatalf("named %q", got)
	}
	if got := OrcaVisualsNamed(orcaVisualLine); got != "Latency by region" {
		t.Fatalf("a reply that is a page alone: %q", got)
	}
	for _, plain := range []string{"just prose\n\n", other, "`" + orcaVisualLine + "`"} {
		if words, pages := OrcaVisuals(plain); words != plain || pages != nil || OrcaVisualsNamed(plain) != plain {
			t.Errorf("%q became %q with %+v", plain, words, pages)
		}
	}
}
