package agents

// Property tests for the row of an Orca bot (bot_row.go), read as the apps get it: from the bot's source, over JSON. The
// rules are stated apart from the code, as what may stand beside what and as what one change may do to a row:
//   - exactly one of the five statuses holds, and the row says that one;
//   - `ask` stands only beside items that wait, and a message can go only to a bot that can be reached;
//   - every text is one plain line of bounded length, and never the marker for having nothing to say;
//   - pausing a bot changes only its status, between idle and paused; a question makes it need the user; a computer that
//     goes away changes only the status and whether a message can go;
//   - the same bot has the same row.

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// drawBot draws a bot as a computer's roster may have it, with any mix of facts, also those an older node leaves out.
func drawBot(t *rapid.T) proto.OrcaBot {
	words := rapid.SampledFrom([]string{"", "NO_REPLY", " NO_REPLY\n", "Done.", "I said NO_REPLY once.",
		"## Done\n\n- the **fix** is [ready](https://example.com/1)", "| a | b |\n| --- | --- |\n| 1 | 2 |", "**cut in the mid",
		"line\r\nbreaks\tand  spaces ", strings.Repeat("long ", 120), strings.Repeat("长", 300)})
	waiting := rapid.IntRange(0, 3).Draw(t, "waiting")
	return proto.OrcaBot{BotID: "bot-1", Name: "Helper",
		Agent:         rapid.SampledFrom([]string{"claude", "codex", "antigravity"}).Draw(t, "agent"),
		AgentLabel:    rapid.SampledFrom([]string{"", "Antigravity"}).Draw(t, "label"),
		Paused:        rapid.Bool().Draw(t, "paused"),
		Specialty:     words.Draw(t, "purpose"),
		HomeSessionID: rapid.SampledFrom([]proto.OrcaRef{"", "chat-1", "chat-1", "chat-1"}).Draw(t, "home"),
		SessionID:     "6f1e2d3c-4b5a-4c69-8d7e-0a1b2c3d4e5f",
		LastActiveMs:  rapid.Int64Range(0, 9).Draw(t, "last active"),
		Folder:        rapid.SampledFrom([]string{"", "/home/example/.orca/bots/helper"}).Draw(t, "folder"),
		NeedsYou:      waiting, Open: waiting + rapid.IntRange(0, 3).Draw(t, "open besides"),
		State: rapid.SampledFrom([]proto.OrcaBotState{
			proto.OrcaBotStateUnknown, proto.OrcaBotStateIdle, proto.OrcaBotStateWorking, proto.OrcaBotStateBlocked, proto.OrcaBotState("future"),
		}).Draw(t, "state"),
		LastSaid: words.Draw(t, "said"), Ask: words.Draw(t, "ask")}
}

func TestRapidBotRow(t *testing.T) {
	var bot proto.OrcaBot
	var name string
	var reachable bool
	registry := NewBotRegistry(nil, nil)
	registry.UseLookup(func(string, string) (BotRow, bool) { return RowOfBot("studio", name, bot, reachable), true })
	src, err := registry.Source(DiscoveredBot("studio", "bot-1", "Helper"))
	if err != nil {
		t.Fatal(err)
	}
	rapid.Check(t, func(t *rapid.T) {
		// rowOf is the row as an app decodes it, and its `bot`.
		rowOf := func(b proto.OrcaBot, there bool) (row, inner map[string]any) {
			bot, reachable = b, there
			list, err := src.Sessions(t.Context())
			if err != nil || len(list) != 1 {
				t.Fatalf("%d rows for one bot: %v", len(list), err)
			}
			raw, _ := json.Marshal(list[0])
			if err := json.Unmarshal(raw, &row); err != nil {
				t.Fatal(err)
			}
			inner, _ = row["bot"].(map[string]any)
			return row, inner
		}
		// without is m less the keys that may differ.
		without := func(m map[string]any, keys ...string) map[string]any {
			m = maps.Clone(m)
			maps.DeleteFunc(m, func(k string, _ any) bool { return slices.Contains(keys, k) })
			return m
		}
		b, there := drawBot(t), rapid.Bool().Draw(t, "reachable")
		name = rapid.SampledFrom([]string{"", "Studio"}).Draw(t, "computer")
		row, inner := rowOf(b, there)
		status, _ := inner["status"].(string)

		away := !there || b.HomeSessionID == ""
		waits := b.NeedsYou > 0 || b.State == proto.OrcaBotStateBlocked
		works := b.State == proto.OrcaBotStateWorking
		holds := map[proto.BotStatus]bool{
			proto.BotUnavailable: away,
			proto.BotNeedsYou:    !away && waits,
			proto.BotWorking:     !away && !waits && works,
			proto.BotPaused:      !away && !waits && !works && b.Paused,
			proto.BotIdle:        !away && !waits && !works && !b.Paused,
		}
		if !holds[proto.BotStatus(status)] {
			t.Fatalf("%q for %+v, reachable %v", status, b, there)
		}

		ask, asks := inner["ask"].(string)
		if inner["needsYou"] != float64(b.NeedsYou) || inner["openItems"] != float64(b.Open) || asks && b.NeedsYou == 0 {
			t.Fatalf("counts and question %v for %+v", inner, b)
		}
		if row["canSend"] == true && (!there || b.Folder == "") {
			t.Fatalf("a message can go to a bot that is not there: %v", row)
		}
		said, _ := row["previewText"].(string)
		purpose, _ := inner["purpose"].(string)
		for what, line := range map[string]string{"previewText": said, "purpose": purpose, "ask": ask} {
			if line != strings.Join(strings.Fields(line), " ") || line == "NO_REPLY" || utf8.RuneCountInString(line) > botLineMax+1 {
				t.Fatalf("%s is %q", what, line)
			}
		}
		if (said == "") != SilentReply(b.LastSaid) {
			t.Fatalf("%q reads %q", b.LastSaid, said)
		}

		paused := b
		paused.Paused = !b.Paused
		row2, inner2 := rowOf(paused, there)
		rest := []any{string(proto.BotIdle), string(proto.BotPaused)}
		if !reflect.DeepEqual(without(row, "bot"), without(row2, "bot")) || !reflect.DeepEqual(without(inner, "status"), without(inner2, "status")) ||
			slices.Contains(rest, inner["status"]) != (inner["status"] != inner2["status"]) || slices.Contains(rest, inner["status"]) != slices.Contains(rest, inner2["status"]) {
			t.Fatalf("pausing turned %v into %v", row, row2)
		}
		asked := b
		asked.NeedsYou, asked.Open, asked.Ask = b.NeedsYou+1, b.Open+1, "Merge it?"
		if _, inner := rowOf(asked, there); inner["ask"] != "Merge it?" || !away && inner["status"] != string(proto.BotNeedsYou) || away && inner["status"] != status {
			t.Fatalf("with one more question: %v", inner)
		}
		here, innerHere := rowOf(b, true)
		gone, innerGone := rowOf(b, false)
		if innerGone["status"] != string(proto.BotUnavailable) || gone["canSend"] != false || !reflect.DeepEqual(without(here, "bot", "canSend"), without(gone, "bot", "canSend")) ||
			!reflect.DeepEqual(without(innerHere, "status"), without(innerGone, "status")) {
			t.Fatalf("its computer went away: %v became %v", here, gone)
		}
		if again, _ := rowOf(b, there); !reflect.DeepEqual(row, again) {
			t.Fatalf("the same bot, another row: %v, then %v", row, again)
		}
	})
}
