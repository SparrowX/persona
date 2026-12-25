// Watch push sizing and batching rules: inline image byte budgets and wire-size
// splitting on whole transcript lines (#13677). The node owns the watch pump,
// peer transport and cursor commits; these pure functions shape every outgoing
// session.items batch.
//
//persona:layer application
package sessionexec

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// pushImageMax is the most image data (base64 bytes) one image of a push carries
// inline, and pushImagesMax the most all the images of one batch of new lines
// carry together: the others go as placeholders the apps fetch on demand, so the
// screenshot of the line just written goes whole and a burst of them does not
// hold the link. pushBytesMax is about the most one session.items push carries;
// a longer batch goes in several, each with its own span (#13677).
const (
	pushImageMax  = 128 << 10
	pushImagesMax = 256 << 10
	pushBytesMax  = 256 << 10
)

// PushPart is one wire-sized slice of a session.items push together with the
// transcript span it covers.
type PushPart struct {
	items []proto.Item
	span  transcript.Span
}

// Items returns the items carried by this push part.
func (p PushPart) Items() []proto.Item { return p.items }

// Span returns the transcript span covered by this push part.
func (p PushPart) Span() transcript.Span { return p.span }

// PushImages returns items whose images carry at most pushImageMax bytes of
// data inline each and pushImagesMax together, the newest first; the others
// become placeholders. items is not changed.
func PushImages(items []proto.Item) []proto.Item {
	var out []proto.Item
	inline := 0
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if it.Image == nil || it.Image.Data == "" {
			continue
		}
		if n := len(it.Image.Data); n <= pushImageMax && inline+n <= pushImagesMax {
			inline += n
			continue
		}
		if out == nil {
			out = append([]proto.Item(nil), items...)
		}
		out[i].Image = it.Image.Placeholder()
	}
	if out == nil {
		return items
	}
	return out
}

// PushParts cuts a batch into pushes of about pushBytesMax each, never between
// two items of one line (a line's items share a seq, and a span ends on a whole
// line). Each part's span starts where the one before ended; the last ends
// where the batch does. A batch that fits, or has no items, is one part.
func PushParts(items []proto.Item, span transcript.Span) []PushPart {
	return PushPartsWithLimit(items, span, pushBytesMax)
}

// PushPartsWithLimit is PushParts with an explicit per-part byte target.
func PushPartsWithLimit(items []proto.Item, span transcript.Span, maxBytes int) []PushPart {
	if maxBytes <= 0 {
		maxBytes = pushBytesMax
	}
	var parts []PushPart
	start, size := 0, 0
	from := span.From
	for i := range items {
		size += ItemSize(items[i])
		lineEnds := i+1 == len(items) || items[i+1].Seq != items[i].Seq
		if size >= maxBytes && lineEnds && i+1 < len(items) && items[i].Seq > from {
			sp := span
			sp.From, sp.To = from, items[i].Seq
			parts = append(parts, PushPart{items: items[start : i+1], span: sp})
			start, size, from = i+1, 0, items[i].Seq
		}
	}
	sp := span
	sp.From = from
	return append(parts, PushPart{items: items[start:], span: sp})
}

// ItemSize is about how many bytes an item takes on the wire: its text, its
// image's data and its tool input/views, which are what make an item large, and
// a little for the rest.
func ItemSize(it proto.Item) int {
	n := 256 + len(it.Text) + len(it.ToolInput)
	if it.Image != nil {
		n += len(it.Image.Data)
	}
	if len(it.ToolViews) > 0 {
		if b, err := json.Marshal(it.ToolViews); err == nil {
			n += len(b)
		}
	}
	return n
}
