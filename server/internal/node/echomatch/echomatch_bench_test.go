package echomatch

import (
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// BenchmarkSplitSpansCoalescedLine covers the split path on a max-sized line
// whose sends each carry marker and native images, including the per-text-item
// marker count added to the gate.
func BenchmarkSplitSpansCoalescedLine(b *testing.B) {
	const sends = 20
	items := make([]proto.Item, 0, sends*3)
	recs := make([]Send, sends)
	for k := 0; k < sends; k++ {
		text := fmt.Sprintf(
			"[Image attached: /tmp/persona-tui-bench-%d/image-%d-0.png]\n\nmessage number %d", k, k, k)
		items = append(items,
			proto.Item{ID: fmt.Sprintf("b%d#0", k), Role: "user", Kind: proto.KindText, Text: text},
			proto.Item{ID: fmt.Sprintf("b%d#1", k), Role: "user", Kind: proto.KindImage},
		)
		recs[k] = NewSend(fmt.Sprintf("message number %d", k), "", 2)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		spans := SplitSpans(items, recs, nil)
		if len(spans) != sends {
			b.Fatalf("got %d spans, want %d", len(spans), sends)
		}
	}
}
