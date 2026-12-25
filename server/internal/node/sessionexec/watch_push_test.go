package sessionexec

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// A batch of new lines carries at most pushImagesMax of image data, the newest images first.
func TestPushImagesBudget(t *testing.T) {
	data := strings.Repeat("A", 100<<10)
	var items []proto.Item
	for i := range 5 {
		items = append(items, proto.Item{ID: fmt.Sprintf("i%d", i), Seq: i + 1, Image: &proto.Image{Mime: "image/png", Data: data}})
	}
	out := PushImages(items)
	for i, it := range out {
		whole := it.Image.Data != ""
		if want := i >= 3; whole != want { // 2 × 100 KiB fit in 256 KiB: the newest two
			t.Fatalf("image %d whole=%t", i, whole)
		}
	}
	if items[0].Image.Data == "" {
		t.Fatal("PushImages changed its input")
	}
}

func TestPushImagesRespectsPerImageLimit(t *testing.T) {
	small := strings.Repeat("S", 20<<10)
	oversize := strings.Repeat("L", pushImageMax+1)
	items := []proto.Item{
		{ID: "small", Seq: 1, Image: &proto.Image{Mime: "image/png", Data: small}},
		{ID: "oversize", Seq: 2, Image: &proto.Image{Mime: "image/png", Data: oversize}},
	}
	out := PushImages(items)
	if out[0].Image.Data != small || out[0].Image.Lazy {
		t.Fatalf("small image unexpectedly replaced: %+v", out[0].Image)
	}
	if out[1].Image.Data != "" || !out[1].Image.Lazy {
		t.Fatalf("oversize image must become a lazy placeholder: %+v", out[1].Image)
	}
}

// PushParts cuts at whole lines, each part's span continuing the last, and keeps an empty batch whole.
func TestPushParts(t *testing.T) {
	big := strings.Repeat("x", 600)
	items := []proto.Item{
		{ID: "a", Seq: 3, Text: big}, {ID: "b", Seq: 3, Text: big}, // one line, never cut apart
		{ID: "c", Seq: 4, Text: big},
		{ID: "d", Seq: 6, Text: "short"},
	}
	parts := PushPartsWithLimit(items, transcript.Span{History: "h", From: 2, To: 7}, 1000)
	if len(parts) != 2 {
		t.Fatalf("%d parts: %+v", len(parts), parts)
	}
	if len(parts[0].Items()) != 2 || parts[0].Span().From != 2 || parts[0].Span().To != 3 || parts[0].Span().History != "h" {
		t.Fatalf("first part %+v", parts[0])
	}
	if len(parts[1].Items()) != 2 || parts[1].Span().From != 3 || parts[1].Span().To != 7 {
		t.Fatalf("second part %+v", parts[1])
	}
	if p := PushPartsWithLimit(nil, transcript.Span{From: 5, To: 9}, 1000); len(p) != 1 || p[0].Span().From != 5 || p[0].Span().To != 9 {
		t.Fatalf("empty batch: %+v", p)
	}
	// Even when the first item of a line alone exceeds maxBytes, PushPartsWithLimit never splits items sharing a Seq.
	sameLine := PushPartsWithLimit(items, transcript.Span{History: "h", From: 2, To: 7}, 800)
	if len(sameLine[0].Items()) != 2 || sameLine[0].Items()[0].ID != "a" || sameLine[0].Items()[1].ID != "b" {
		t.Fatalf("cut mid-line between same-Seq items: %+v", sameLine[0].Items())
	}
}

func TestPushPartsAccountsForToolViews(t *testing.T) {
	vBig := wire.View{Title: strings.Repeat("route ", 60)}
	parts := PushPartsWithLimit([]proto.Item{
		{ID: "i1#0", Seq: 1, Kind: proto.KindToolResult, ToolViews: []wire.View{vBig}},
		{ID: "i2#0", Seq: 2, Kind: proto.KindText, Text: "after"},
	}, transcript.Span{History: "h", From: 0, To: 2}, 600)
	if len(parts) != 2 {
		t.Fatalf("expected PushPartsWithLimit to split oversized ToolViews batch into 2 parts, got %d", len(parts))
	}
	if parts[0].Span().From != 0 || parts[0].Span().To != 1 || parts[1].Span().From != 1 || parts[1].Span().To != 2 {
		t.Fatalf("unexpected spans: %+v, %+v", parts[0].Span(), parts[1].Span())
	}
}
