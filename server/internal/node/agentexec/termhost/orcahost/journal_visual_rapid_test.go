package orcahost

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// visualLine is a line of a reply and the page it asks for, "" when it asks for none.
type visualLine struct{ text, page string }

func rapidVisualReply(t *rapid.T) (lines []visualLine) {
	code := false
	for i := range rapid.IntRange(1, 14).Draw(t, "lines") {
		name := fmt.Sprintf("p%d.html", i)
		line := visualLine{text: fmt.Sprintf(`::orca-visual{file="%s" title="Page %d"}`, name, i)}
		switch rapid.IntRange(0, 6).Draw(t, "line") {
		case 0, 1, 2:
			if !code {
				line.page = name
			}
		case 3:
			line.text = "```"
			code = !code
		case 4:
			line.text = rapid.SampledFrom([]string{fmt.Sprintf(`::persona-visual{file="/home/example/%s"}`, name), `::orca-visual{file="../` + name + `"}`,
				"> " + line.text, line.text + " there"}).Draw(t, "other")
		case 5:
			line.text = ""
		default:
			line.text = rapid.StringMatching(`[a-zA-Z0-9 ,.é延🙂]{1,20}`).Draw(t, "words")
		}
		lines = append(lines, line)
	}
	return lines
}

// A reply with pages in an Orca chat, written line by line as it is there and read at every step:
//   - it shows the pages its lines ask for so far, in their order, the first eight and nothing else, after its words, which
//     have every other line as written;
//   - what has an id keeps being that: the words are the row's first item and the pages the ones after it, however the
//     reply goes on, so an app that puts items in the place of the one with their id never mixes them up;
//   - the chat's other rows show the same whatever this one says;
//   - session.item gives each of them as the page does;
//   - the bots' log has the same words, names those pages after them and says nothing else.
func TestRapidAReplysPagesInTheJournal(tt *testing.T) {
	c, chats := newPagedChat(tt), 0
	rapid.Check(tt, func(t *rapid.T) {
		chats++
		chat, j := fmt.Sprintf("chat_%d", chats), orcarttest.NewJournal("ep-1")
		c.fake.SetJournal(chat, j)
		r := journalReads{ctx: c.Context(), b: c.b, chat: chat}
		j.Write("u1", said("user", "Show me"))
		if rapid.Bool().Draw(t, "work before") {
			j.Write("tool:c1", called("c1", "shell", `{"command":"make"}`, "completed", ended("ok", 0)))
		}
		lines := rapidVisualReply(t)
		place, known, before := 0, map[string]string{}, []proto.Item(nil)
		for n := 1; n <= len(lines); n++ {
			var text, words, pages []string
			for _, line := range lines[:n] {
				text = append(text, line.text)
				if line.page != "" && len(pages) < 8 {
					pages = append(pages, line.page)
				} else if strings.TrimSpace(line.text) != "" {
					words = append(words, strings.TrimSpace(line.text))
				}
			}
			if strings.TrimSpace(strings.Join(text, "")) == "" {
				continue
			}
			j.Write("a1", replyOf(text...))
			items := r.page(t, orcaItemsParams{Turns: 1}).Items
			if place == 0 {
				place = items[len(items)-1].Seq
			}
			at := slices.IndexFunc(items, func(it proto.Item) bool { return it.Seq == place })
			reply := items[at:]
			var said, shown []string
			for i, it := range reply {
				what := it.Kind
				if it.Kind == proto.KindVisualization {
					what, shown = what+" "+it.Visualization.Path, append(shown, it.Visualization.Path)
					if it.ID != fmt.Sprintf("%d#%d", place, len(shown)) {
						t.Fatalf("page %d has the id %s", len(shown), it.ID)
					}
				} else if i != 0 || it.Kind != proto.KindText || it.Role != "assistant" || it.ID != fmt.Sprintf("%d#0", place) {
					t.Fatalf("item %d of the reply is %+v", i, it)
				}
				if was, ok := known[it.ID]; ok && was != what {
					t.Fatalf("%s was %q and is %q", it.ID, was, what)
				}
				known[it.ID] = what
				for _, line := range strings.Split(it.Text, "\n") {
					if line = strings.TrimSpace(line); line != "" {
						said = append(said, line)
					}
				}
				if one, err := c.b.item(c.Context(), chat, it.ID); err != nil || one.(proto.Item).ID != it.ID || one.(proto.Item).Text != it.Text ||
					!reflect.DeepEqual(one.(proto.Item).Visualization, it.Visualization) {
					t.Fatalf("%s alone: %+v, %v", it.ID, one, err)
				}
			}
			if !slices.Equal(shown, pages) || !slices.Equal(said, words) {
				t.Fatalf("the reply %q shows\n%q and %q, want\n%q and %q", text, said, shown, words, pages)
			}
			log := botMessages(rowsOf(tt, j), false)
			var logged []string
			for _, line := range strings.Split(log[len(log)-1].Blocks[0].Text, "\n") {
				if line = strings.TrimSpace(line); line != "" {
					logged = append(logged, line)
				}
			}
			if len(pages) > 0 {
				names := make([]string, len(pages))
				for i, page := range pages {
					names[i] = "Page " + strings.TrimSuffix(strings.TrimPrefix(page, "p"), ".html")
				}
				words = append(slices.Clone(words), strings.Join(names, ", "))
			}
			if !slices.Equal(logged, words) {
				t.Fatalf("the bots' log says\n%q, want\n%q", logged, words)
			}
			if before == nil {
				before = items[:at]
			}
			if !reflect.DeepEqual(items[:at], before) {
				t.Fatalf("the rows before the reply show %v, and showed %v", kindsOf(items[:at]), kindsOf(before))
			}
		}
	})
}
