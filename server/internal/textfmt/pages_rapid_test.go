package textfmt

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// Whatever a chat holds, for a reader that is not shown its pages:
//   - no page is left as an item, and each is named exactly once, at its reply's place and in the order of its reply's pages;
//   - everything else comes through in its order, unchanged but for the names a reply's words end with;
//   - the items given are not written to, a chat without pages comes back as it is, and a second pass finds nothing to do.
func TestRapidPagesInWordsLosesNothing(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var items []proto.Item
		pages := 0
		for seq := range rapid.IntRange(0, 8).Draw(t, "lines") {
			role := rapid.SampledFrom([]string{"assistant", "assistant", "user"}).Draw(t, "role")
			for n := range rapid.IntRange(1, 4).Draw(t, "items") {
				it := proto.Item{ID: fmt.Sprintf("%d#%d", seq, n), Seq: seq, Role: role}
				switch it.Kind = rapid.SampledFrom([]string{proto.KindText, proto.KindVisualization, proto.KindVisualization, proto.KindToolUse, proto.KindThinking}).Draw(t, "kind"); it.Kind {
				case proto.KindVisualization:
					pages++
					it.Visualization = &proto.Visualization{Path: fmt.Sprintf(`/home/example/page%d.html`, pages)}
					if rapid.Bool().Draw(t, "titled") {
						it.Visualization.Title = fmt.Sprintf(" page%d \n", pages)
					}
				default:
					it.Text = rapid.StringMatching(`[a-z é延\n]{0,20}`).Draw(t, "text")
				}
				items = append(items, it)
			}
		}
		given := slices.Clone(items)
		for i, it := range items {
			if it.Visualization != nil {
				v := *it.Visualization
				given[i].Visualization = &v
			}
		}
		words := func(title string) string { return "<" + strings.TrimSuffix(title, ".html") + ">" }
		got := PagesInWords(items, words)
		if !reflect.DeepEqual(items, given) {
			t.Fatalf("the items given were written to: %+v", items)
		}
		if pages == 0 {
			if len(items) > 0 && &got[0] != &items[0] {
				t.Fatal("a chat without pages was copied")
			}
			return
		}
		if again := PagesInWords(got, words); &again[0] != &got[0] {
			t.Fatal("a second pass finds a page")
		}

		// Walk both: an item of got is one given, a reply with the names after its words, or a page in words.
		rest, page := given, 0
		for _, it := range got {
			if len(rest) == 0 {
				t.Fatalf("%+v was added", it)
			}
			first := rest[0]
			rest = rest[1:]
			var names []string
			if first.Kind == proto.KindVisualization {
				page++
				names = append(names, fmt.Sprintf("<page%d>", page))
			}
			joins := first.Kind == proto.KindVisualization || first.Kind == proto.KindText
			for joins && len(rest) > 0 && rest[0].Kind == proto.KindVisualization && rest[0].Seq == first.Seq {
				page++
				names = append(names, fmt.Sprintf("<page%d>", page))
				rest = rest[1:]
			}
			want := first
			if len(names) > 0 {
				if first.Kind == proto.KindText {
					names = slices.Insert(names, 0, first.Text)
				}
				want.Kind, want.Text, want.Visualization = proto.KindText, strings.Join(names, "\n\n"), nil
			}
			if !reflect.DeepEqual(it, want) {
				t.Fatalf("%+v\nwant %+v", it, want)
			}
		}
		if len(rest) > 0 || page != pages {
			t.Fatalf("%d of %d pages named, left over %+v", page, pages, rest)
		}
	})
}
