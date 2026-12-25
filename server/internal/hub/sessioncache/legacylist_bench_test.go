package sessioncache

import (
	"io"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// BenchmarkLegacyList: GET /api/v1/sessions' whole-list answer for 2,000 sessions on one machine, written by
// LegacyList (append) and by the json.Encoder it replaced (encoder, legacyListByEncoder), to a writer that keeps none.
func BenchmarkLegacyList(b *testing.B) {
	list := legacyBenchList(2000)
	b.Run("append", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			out := NewLegacyList(io.Discard, i18n.En)
			out.Add(list, "assistant")
			out.Close()
		}
	})
	b.Run("encoder", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			legacyListByEncoder(io.Discard, [][]proto.Session{list}, []string{"assistant"}, i18n.En)
		}
	})
}
