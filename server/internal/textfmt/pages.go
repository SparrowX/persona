package textfmt

import (
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// PagesInWords is items for a reader that is not shown a reply's HTML pages (proto.KindVisualization): words says each
// one, by its title or else its file name, at the end of the reply. Not in an item of its own: the apps take a turn's last
// words for its answer and fold the ones before them away. A reply of pages alone becomes those words. items may be
// shared: they are never modified, and come back as they are when there is no page among them.
func PagesInWords(items []proto.Item, words func(title string) string) []proto.Item {
	var out []proto.Item
	for i, it := range items {
		if it.Kind != proto.KindVisualization {
			if out != nil {
				out = append(out, it)
			}
			continue
		}
		if out == nil {
			out = append(make([]proto.Item, 0, len(items)), items[:i]...)
		}
		text := words(pageTitle(it.Visualization))
		if n := len(out) - 1; n >= 0 && out[n].Seq == it.Seq && out[n].Kind == proto.KindText && out[n].Role == it.Role {
			out[n].Text += "\n\n" + text
			continue
		}
		it.Kind, it.Text, it.Visualization = proto.KindText, text, nil
		out = append(out, it)
	}
	if out == nil {
		return items
	}
	return out
}

// pageTitle is a page's title on one line, else its file name.
func pageTitle(v *proto.Visualization) string {
	if v == nil {
		return ""
	}
	if title := OneLine(v.Title); title != "" {
		return title
	}
	return v.Path[strings.LastIndexAny(v.Path, `/\`)+1:]
}

// pagesNamed is items for a transcript read as text, whose reader may say what the chat shows.
func pagesNamed(items []proto.Item) []proto.Item {
	return PagesInWords(items, func(title string) string { return "[HTML page shown in the chat: " + title + "]" })
}
