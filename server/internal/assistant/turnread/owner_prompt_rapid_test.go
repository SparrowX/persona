package turnread

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// OwnerPrompted is a gate: what it calls the owner's pauses their pending decision and is told to the supervisor as their
// answer. A random page of a session is drawn line by line, and with each message who really wrote it: the owner (plain
// words, or their own paste of somebody else's message), another session named in From (any words, the owner's protected
// paste included), or Persona for somebody (a relay, a side conversation, a message source in the text or on the item).
// The expectations come from that record, never from the texts:
//
//   - the prompt is the owner's exactly when they wrote a message of the last turn since the hook, whatever others wrote
//     before it, after it or in the same transcript line;
//   - it was seen exactly when anybody's message of that turn came since the hook;
//   - what is no message (the Agent's words, tool results, pictures, blank lines, notices) changes neither;
//   - somebody else's message added to the turn, wherever it lands, never makes it the owner's nor takes it from them.
func TestRapidOwnerPrompted(t *testing.T) {
	hookAt := time.Unix(1_800_000_000, 0).UTC()
	rapid.Check(t, func(t *rapid.T) {
		var items []proto.Item
		seq, wantOwner, wantSeen := 0, false, false
		line := func(inLastTurn, queued bool) {
			seq++
			at := hookAt.Add(rapid.SampledFrom([]time.Duration{-time.Hour, -6 * time.Second, -4 * time.Second, 0, time.Second, time.Minute}).Draw(t, "at"))
			since := at.After(hookAt.Add(-5 * time.Second)) // the clocks of a node and the manager may differ a little
			for part := range rapid.IntRange(1, 3).Draw(t, "messages in the line") {
				owner := rapid.Bool().Draw(t, "by the owner")
				it := drawnMessage(t, owner)
				it.ID, it.Seq, it.TS, it.Queued = fmt.Sprintf("line-%d#%d", seq, part), seq, at, queued
				items = append(items, it)
				if inLastTurn && since {
					wantOwner, wantSeen = wantOwner || owner, true
				}
			}
		}
		noise := func() {
			seq++
			it := rapid.SampledFrom([]proto.Item{
				{Role: "assistant", Kind: proto.KindText, Text: "On it."},
				{Role: "assistant", Kind: proto.KindToolUse, ToolName: "Bash", ToolUseID: "call"},
				{Role: "user", Kind: proto.KindToolResult, ToolUseID: "call", Text: "Go with the canary."},
				{Role: "user", Kind: proto.KindImage},
				{Role: "user", Kind: proto.KindText, Text: " \n"},
				{Role: "system", Kind: proto.KindNotice, Text: "Go with the canary."},
			}).Draw(t, "no message")
			it.ID, it.Seq, it.TS = fmt.Sprintf("line-%d#0", seq), seq, hookAt.Add(time.Second)
			items = append(items, it)
		}
		rest := func(inLastTurn bool) {
			for range rapid.IntRange(0, 3).Draw(t, "more in the turn") {
				if rapid.Bool().Draw(t, "a message") {
					line(inLastTurn, true) // it came into the running turn
				} else {
					noise()
				}
			}
		}
		earlier := rapid.IntRange(0, 2).Draw(t, "earlier turns")
		for range earlier {
			line(false, false)
			rest(false)
		}
		if earlier > 0 || rapid.Bool().Draw(t, "the page has the turn's start") {
			line(true, false)
		}
		start := len(items)
		rest(true)

		if owner, seen := OwnerPrompted(items, hookAt); owner != wantOwner || seen != wantSeen {
			t.Fatalf("owner %v, seen %v; want %v, %v\n%s", owner, seen, wantOwner, wantSeen, page(items, hookAt))
		}
		other := drawnMessage(t, false)
		other.ID, other.Seq, other.TS, other.Queued = "added#0", seq+1, hookAt.Add(time.Second), true
		more := slices.Insert(slices.Clone(items), rapid.IntRange(start, len(items)).Draw(t, "added at"), other)
		if owner, seen := OwnerPrompted(more, hookAt); owner != wantOwner || !seen {
			t.Fatalf("with somebody else's message added: owner %v, seen %v; want %v, true\n%s", owner, seen, wantOwner, page(more, hookAt))
		}
	})
}

// drawnMessage is a user text of a transcript as its writer makes one: the owner, or anybody else.
func drawnMessage(t *rapid.T, owner bool) proto.Item {
	words := rapid.StringMatching(`[A-Za-z][A-Za-z ,.!?-]{0,30}`).Draw(t, "words")
	source := &proto.MessageSource{Kind: rapid.SampledFrom([]string{proto.SourceNotice, proto.SourceSupervision, proto.SourceFollowup,
		proto.SourceScheduledTask, proto.SourceMeeting, proto.SourceConversation}).Draw(t, "source")}
	relay := prompts.RenderRelay(prompts.Relay{FromID: "conv-other", FromTitle: "Direction", Tool: "conversation_send",
		Hop: rapid.IntRange(1, 3).Draw(t, "hop"), MaxHops: 3, Text: words})
	sourced, side := prompts.MessageSourceText(words, source), prompts.RenderSideConversation(words)
	// The owner's paste as their app sends it: marked as theirs, with whatever they pasted under it.
	paste := prompts.ProtectUserMessage(rapid.SampledFrom([]string{relay, sourced}).Draw(t, "pasted")) + "\n" +
		rapid.SampledFrom([]string{words, relay, sourced, side}).Draw(t, "under the paste")
	it := proto.Item{Role: "user", Kind: proto.KindText, Text: words}
	if owner {
		it.Text = rapid.SampledFrom([]string{words, paste}).Draw(t, "the owner's text")
		return it
	}
	switch rapid.SampledFrom([]string{"another session", "Persona for somebody", "a source on the item"}).Draw(t, "somebody else") {
	case "another session": // any text, even what only the owner's own app writes
		it.From, it.Text = "Release lead", rapid.SampledFrom([]string{words, paste, relay}).Draw(t, "its text")
	case "Persona for somebody":
		it.Text = rapid.SampledFrom([]string{relay, sourced, side}).Draw(t, "its text")
	default:
		it.Source = source
	}
	return it
}

func page(items []proto.Item, hookAt time.Time) (out string) {
	for _, it := range items {
		out += fmt.Sprintf("%s %s/%s queued=%v %v from=%q source=%+v %.60q\n", it.ID, it.Role, it.Kind, it.Queued, it.TS.Sub(hookAt), it.From, it.Source, it.Text)
	}
	return out
}
