package orcart_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/journalwire"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
)

// The real history page shape (agentSession.history): stable journal items and an opaque cursor for the next older page.
func TestHistoryReadsJournalItemsAndOlderCursor(t *testing.T) {
	f := orcarttest.New(t)
	f.Handle("agentSession.history", func(p map[string]any) any {
		page := map[string]any{
			"sessionId": chat, "epoch": "epoch-1", "fence": 7, "direction": p["direction"],
			"working": true, "hasOlder": true, "hasNewer": false,
			"items": []any{
				map[string]any{"itemId": "assistant-2", "revision": 3, "sequence": 12, "sequenceIndex": 1, "observedAt": 1793850002000,
					"body": map[string]any{"kind": "message", "role": "assistant", "blocks": []any{map[string]any{"type": "text", "text": "Bot reply"}}}},
				map[string]any{"itemId": "user-1", "revision": 1, "sequence": 11, "observedAt": 1793850001000,
					"body": map[string]any{"kind": "message", "role": "user", "blocks": []any{map[string]any{"type": "text", "text": "Assign a task"}}}},
			},
			"window": map[string]any{"nextCursor": map[string]any{"epoch": "epoch-1", "sequence": 11}},
		}
		return map[string]any{"ok": true, "page": page, "providerSession": map[string]any{"id": "provider-1"}}
	})
	c := &orcart.Client{MetaPath: f.MetaPath}
	page, err := c.History(context.Background(), chat, "", 2)
	if err != nil {
		t.Fatal(err)
	}
	if page.Fence != 7 || !page.Working || !page.HasOlder || len(page.Items) != 2 {
		t.Fatalf("page %+v", page)
	}
	first := page.Items[0]
	if first.ItemID != "assistant-2" || first.Sequence != 12 || first.SequenceIndex != 1 || first.ObservedAt != 1793850002000 ||
		first.Body.Kind != "message" || first.Body.Role != "assistant" || len(first.Body.Blocks) != 1 || first.Body.Blocks[0].Text != "Bot reply" {
		t.Fatalf("first item %+v", first)
	}
	if page.NextCursor == "" {
		t.Fatal("an older page has a cursor")
	}
	if _, err := c.History(context.Background(), chat, page.NextCursor, 2); err != nil {
		t.Fatal(err)
	}
	calls := f.Params("agentSession.history")
	if len(calls) != 2 || calls[0]["direction"] != "tail" || calls[1]["direction"] != "before" || calls[0]["limit"] != float64(2) {
		t.Fatalf("history calls %#v", calls)
	}
	cursor, ok := calls[1]["cursor"].(map[string]any)
	if !ok || cursor["epoch"] != "epoch-1" || cursor["sequence"] != float64(11) {
		t.Fatalf("older cursor %#v", calls[1]["cursor"])
	}
	if got := f.Invalid(); len(got) != 0 {
		t.Fatalf("schema rejected history: %v", got)
	}
}

func TestHistoryRejectsBadCursorWithoutCallingOrca(t *testing.T) {
	f := orcarttest.New(t)
	c := &orcart.Client{MetaPath: f.MetaPath}
	if _, err := c.History(context.Background(), chat, "not-a-cursor", 40); err == nil {
		t.Fatal("bad cursor accepted")
	}
	if n := f.Count("agentSession.history"); n != 0 {
		t.Fatalf("%d upstream calls for a bad cursor", n)
	}
}

// The fake validates the same strict history params used by Orca, not a Persona-invented transport.
func TestHistoryRequestMatchesOrcaSchema(t *testing.T) {
	f := orcarttest.New(t)
	f.Handle("agentSession.history", func(map[string]any) any {
		return map[string]any{"ok": true, "page": map[string]any{"sessionId": chat, "epoch": "e", "items": []any{}, "window": map[string]any{}}}
	})
	c := &orcart.Client{MetaPath: f.MetaPath}
	if _, err := c.History(context.Background(), chat, "", 40); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(f.Params("agentSession.history")[0])
	var decoded map[string]any
	_ = json.Unmarshal(raw, &decoded)
	if decoded["sessionId"] != chat || decoded["direction"] != "tail" || decoded["limit"] != float64(40) {
		t.Fatalf("params %s", raw)
	}
}

// Why Orca cannot go on from a cursor is an error a reader tells apart: another epoch is another history, anything else
// only a place the journal no longer knows, in either direction.
func TestJournalNamesAReset(t *testing.T) {
	f, j := orcarttest.New(t), orcarttest.NewJournal("ep-1")
	f.SetJournal(chat, j)
	c := &orcart.Client{MetaPath: f.MetaPath}
	for range 3 {
		j.Write("reply", map[string]any{"kind": "message", "role": "assistant", "blocks": []any{}})
	}
	at := func(epoch string, sequence int64) *orcart.HistoryCursor {
		return &orcart.HistoryCursor{Epoch: epoch, Sequence: sequence}
	}
	page, err := c.Journal(context.Background(), chat, "after", at("ep-1", 1), 200)
	if err != nil || len(page.Items) != 1 || page.Items[0].Sequence != 1 || page.Items[0].Revision != 3 || page.Next != 3 || page.Live != 3 || page.HasNewer {
		t.Fatalf("a row written again: %+v, %v", page, err)
	}
	j.Forget()
	for _, c2 := range []struct {
		direction string
		cursor    *orcart.HistoryCursor
		want      orcart.JournalReset
	}{
		{"after", at("ep-1", 1), "cursor_compacted"}, {"after", at("ep-1", 4), "cursor_ahead"}, {"before", at("ep-1", 4), "cursor_ahead"},
		{"after", at("ep-0", 1), journalwire.ResetEpochChanged}, {"before", at("ep-0", 1), journalwire.ResetEpochChanged},
	} {
		if _, err := c.Journal(context.Background(), chat, c2.direction, c2.cursor, 200); !errors.Is(err, c2.want) {
			t.Errorf("%s %+v: %v, want %s", c2.direction, *c2.cursor, err, c2.want)
		}
	}
}

// agentSession.item has whole what a page cut.
func TestJournalRowIsWhole(t *testing.T) {
	f, j := orcarttest.New(t), orcarttest.NewJournal("ep-1")
	f.SetJournal(chat, j)
	c := &orcart.Client{MetaPath: f.MetaPath, ReadOnly: true} // a read: the client of the live checks may make it
	output := strings.Repeat("a line\n", 5000)
	j.Write("tool:c1", map[string]any{"kind": "tool-call", "callId": "c1", "name": "shell", "input": map[string]any{"command": "cat"}, "state": "completed", "output": output})
	page, err := c.Journal(context.Background(), chat, "tail", nil, 20)
	if err != nil || !page.Items[0].Shortened || !page.Items[0].Body.Output.Truncated || len(page.Items[0].Body.Output.Head) != 16<<10 || page.Items[0].Body.Output.ByteLength != len(output) {
		t.Fatalf("on a page: %+v, %v", page, err)
	}
	row, err := c.JournalRow(context.Background(), chat, "tool:c1")
	if err != nil || row == nil || row.Body.Output.Head != output || row.Body.Output.Truncated || row.Sequence != 1 {
		t.Fatalf("alone: %+v, %v", row, err)
	}
	if row, err := c.JournalRow(context.Background(), chat, "tool:gone"); row != nil || err != nil {
		t.Fatalf("a row that is not there: %+v, %v", row, err)
	}
	if bad := f.Invalid(); len(bad) != 0 {
		t.Fatalf("schema rejected %v", bad)
	}
}

// A newer Orca may write a field in another shape: it reads as empty, and the row and its page are read all the same.
func TestJournalReadsRowsOfANewerOrca(t *testing.T) {
	f, j := orcarttest.New(t), orcarttest.NewJournal("ep-1")
	f.SetJournal(chat, j)
	j.Write("a", map[string]any{"kind": "tool-call", "callId": "c1", "name": "shell", "input": []any{1}, "state": "completed", "output": 7, "mcpIdentity": "docs"})
	j.Write("b", map[string]any{"kind": "message", "role": "assistant", "blocks": "words"})
	j.Write("c", map[string]any{"kind": "message", "role": "assistant", "blocks": []any{map[string]any{"type": "text", "text": "Still here."}}})
	page, err := (&orcart.Client{MetaPath: f.MetaPath}).Journal(context.Background(), chat, "tail", nil, 20)
	if err != nil || len(page.Items) != 3 {
		t.Fatalf("page %+v, %v", page, err)
	}
	if call := page.Items[0].Body; call.CallID != "c1" || string(call.Input) != "[1]" || call.State != "completed" || call.Output.Head != "" || call.MCP.Server != "" {
		t.Errorf("the call %+v", call)
	}
	if page.Items[2].Body.Blocks[0].Text != "Still here." {
		t.Errorf("the reply %+v", page.Items[2].Body)
	}
}

// How full a chat's context is, from each of the ways Orca knows it; nothing when it does not.
func TestOptionsContextUse(t *testing.T) {
	f := orcarttest.New(t)
	c := &orcart.Client{MetaPath: f.MetaPath}
	for _, tc := range []struct {
		usage        string
		used, window int
	}{
		{`{"current":{"used":{"kind":"report","usedTokens":52000,"windowTokens":258400,"percentage":20}}}`, 52000, 258400},
		{`{"current":{"used":{"kind":"report","usedTokens":0,"windowTokens":258400,"percentage":0},"window":{"tokens":1000}}}`, 0, 258400},
		{`{"current":{"used":{"kind":"estimate","usage":{"inputTokens":9000,"cacheCreationInputTokens":500,"cacheReadInputTokens":300,"outputTokens":77}},"window":{"tokens":1048576}}}`, 9800, 1048576},
		{`{"current":{"used":{"kind":"percentage","percentage":25},"window":{"tokens":200000}}}`, 50000, 200000},
		{`{"current":{"used":{"kind":"unknown"},"window":{"tokens":200000}}}`, 0, 200000},
		{`{"current":null}`, 0, 0}, {`null`, 0, 0},
	} {
		f.Handle("agentSession.options", func(map[string]any) any {
			return map[string]any{"current": map[string]any{"model": "m"}, "contextUsage": json.RawMessage(tc.usage)}
		})
		o, err := c.Options(context.Background(), chat)
		if err != nil || o.Model != "m" || o.ContextTokens != tc.used || o.ContextWindow != tc.window {
			t.Errorf("%s: %+v, %v; want %d of %d", tc.usage, o, err, tc.used, tc.window)
		}
	}
}
