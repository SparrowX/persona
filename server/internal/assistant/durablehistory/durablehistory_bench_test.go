package durablehistory

// Hot-path benchmarks for durable history: committed-watermark bounds,
// coverage helpers, quiet book operations, delta keys/helpers, page taking and
// page end computation. Fixtures are immutable or bounded per iteration so
// iterations do not carry state into one another.

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/histguard"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func BenchmarkRapidCommittedPersistPrefix(b *testing.B) {
	items := deltaItems(100)
	commit := 60
	for _, tc := range []struct {
		name   string
		commit *int
	}{
		{"nil", nil},
		{"partial", &commit},
		{"full", func() *int { v := 100; return &v }()},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				kept, _, _ := committedPersistPrefix(items, tc.commit, 100)
				if len(kept) == 0 {
					b.Fatal("no items kept")
				}
			}
		})
	}
}

func BenchmarkRapidMaxCommittedWatermark(b *testing.B) {
	a, c := 3, 7
	pages := []Page{{CommittedToSeq: &a}, {CommittedToSeq: nil}, {CommittedToSeq: &c}}
	b.ReportAllocs()
	for b.Loop() {
		if got := maxCommittedWatermark(pages...); got == nil || *got != 7 {
			b.Fatalf("watermark = %v", got)
		}
	}
}

func BenchmarkRapidQuietCoverageAndComplete(b *testing.B) {
	tail := 100
	h := &db.ConversationHistory{Revision: 5, TailSeq: &tail, Coverage: []logwire.Range{{From: 0, Through: 100}}}
	b.Run("coveredFromStart", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if coveredFromStart(h) != 100 {
				b.Fatal("unexpected covered start")
			}
		}
	})
	b.Run("quietComplete", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if !quietComplete(h, 5) {
				b.Fatal("expected complete")
			}
		}
	})
}

func BenchmarkRapidQuietBookNextRequeue(b *testing.B) {
	c := &Component{}
	c.history.quiet.pending = map[string][]proto.Session{}
	row := proto.Session{SessionID: "s1", Rev: 1}
	b.ReportAllocs()
	for b.Loop() {
		c.quietRequeue("pc", row)
		if _, ok := c.quietNext("pc"); !ok {
			b.Fatal("pending row missing")
		}
	}
}

func BenchmarkRapidQuietMarkDone(b *testing.B) {
	c := &Component{}
	k := searchKey{"pc", "s1"}
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		c.quietMarkDone(k, int64(i))
		if !c.quietDone(k, int64(i)) {
			b.Fatal("done mark missing")
		}
	}
}

func BenchmarkRapidNewestHistoryRead(b *testing.B) {
	p := Params{SessionID: "s1", LazyImages: true}
	b.ReportAllocs()
	for b.Loop() {
		if !newestHistoryRead(p) {
			b.Fatal("expected newest read")
		}
	}
}

func BenchmarkRapidDeltaFlightKey(b *testing.B) {
	ctx := context.WithValue(context.Background(), histguard.LogicalSourceKey{}, true)
	b.ReportAllocs()
	for b.Loop() {
		if deltaFlightKey(ctx, "pc", "s1", "h1", 42) == "" {
			b.Fatal("empty flight key")
		}
	}
}

func BenchmarkRapidNoteDeltaSynced(b *testing.B) {
	c := &Component{}
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	UseClock(c, func() time.Time { return now })
	k := searchKey{"pc", "s1"}
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		c.noteDeltaSynced(k, uint64(i), int64(i))
	}
}

var rapidDHDeltaUpgradeSink bool

func BenchmarkRapidDeltaItemNeedsUpgrade(b *testing.B) {
	items := []proto.Item{
		{Kind: proto.KindText, Text: "plain", FullSize: 0},
		{Kind: proto.KindText, Text: "truncated", FullSize: 2048},
		{Kind: proto.KindToolResult, Text: "The tool's output was truncated (12 bytes). You can find the full output in a file at /x/steps/1/output.txt.", FullSize: 0},
		{Kind: proto.KindText, Text: "oversized", FullSize: 1 << 20},
	}
	b.ReportAllocs()
	for b.Loop() {
		for i := range items {
			rapidDHDeltaUpgradeSink = deltaItemNeedsUpgrade(items[i])
		}
	}
}

func BenchmarkRapidAnswerPage(b *testing.B) {
	page := Page{Items: deltaItems(20), History: "h1", ToSeq: rapidDHPtr(20)}
	b.Run("encoded", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := answerPage(nil, page); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("taken", func(b *testing.B) {
		take := func(Page) {}
		b.ReportAllocs()
		for b.Loop() {
			if raw, err := answerPage(take, page); err != nil || string(raw) != "null" {
				b.Fatalf("raw=%s err=%v", raw, err)
			}
		}
	})
}

func BenchmarkRapidPageEndSeq(b *testing.B) {
	to := 20
	page := Page{Items: deltaItems(20), ToSeq: &to}
	b.ReportAllocs()
	for b.Loop() {
		if page.endSeq() != 20 {
			b.Fatal("unexpected end seq")
		}
	}
}

func BenchmarkRapidPageTakerLookup(b *testing.B) {
	ctx := WithPageTaker(context.Background(), func(Page) {})
	b.ReportAllocs()
	for b.Loop() {
		if take, _ := pageTaker(ctx); take == nil {
			b.Fatal("taker missing")
		}
	}
}
