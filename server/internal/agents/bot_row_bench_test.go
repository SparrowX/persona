package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// BenchmarkBotList lists six bots. "held" answers with the rows the manager keeps; "asked" asks each bot's computer in
// turn, as every list did before #41188 and one of bots nobody has read yet still does. This computer answers at once:
// the way to a real one and its three calls to Orca come on top, for each bot.
func BenchmarkBotList(b *testing.B) {
	page, _ := json.Marshal(BotPage{CanSend: true, RankTimeMs: 100, SessionID: "chat-1", Messages: []Message{
		{ExternalID: "m1", Role: "assistant", CreateTimeMs: 100, Blocks: []Block{{Type: "text", Text: "Done."}}}}})
	caller := BotCallFunc(func(_ context.Context, _, _ string, params, out any) error {
		if _, err := json.Marshal(params); err != nil {
			return err
		}
		return json.Unmarshal(page, out)
	})
	row := RowOfBot("studio", "Studio", proto.OrcaBot{BotID: "bot-1", Name: "Helper", Agent: "claude", HomeSessionID: "chat-1", LastActiveMs: 100,
		Folder: "/home/example/.orca/bots/helper", State: proto.OrcaBotStateIdle, LastSaid: "Done."}, true)
	for _, kind := range []string{"asked", "held"} {
		b.Run(kind, func(b *testing.B) {
			held := kind == "held"
			registry := NewBotRegistry(nil, caller)
			registry.UseLookup(func(string, string) (BotRow, bool) { return row, held })
			var sources []*BotSource
			for i := range 6 {
				src, err := registry.Source(DiscoveredBot("studio", fmt.Sprintf("bot-%d", i), "Helper"))
				if err != nil {
					b.Fatal(err)
				}
				sources = append(sources, src)
			}
			b.ReportAllocs()
			for b.Loop() {
				for _, src := range sources {
					if list, err := src.Sessions(b.Context()); err != nil || len(list) != 1 || (list[0].Bot != nil) != held {
						b.Fatal(list, err)
					}
				}
			}
		})
	}
}

// BenchmarkRowOfBot makes one bot's row of what its computer's roster says: once for each bot and read, not for a list.
func BenchmarkRowOfBot(b *testing.B) {
	bot := helperBot()
	b.ReportAllocs()
	for b.Loop() {
		RowOfBot("studio", "Studio", bot, true)
	}
}
