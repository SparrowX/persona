package orcart_test

import (
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
)

// A message Orca still holds has a row that will move. It is on no page until it is in the place it keeps, however that
// comes about; a row the page says nothing of is there. The journal's end counts the held one all the same.
func TestJournalLeavesOutAMessageOrcaHolds(t *testing.T) {
	f, j := orcarttest.New(t), orcarttest.NewJournal("ep-1")
	f.SetJournal(chat, j)
	c := &orcart.Client{MetaPath: f.MetaPath}
	words := func(role, text string) map[string]any {
		return map[string]any{"kind": "message", "role": role, "blocks": []any{map[string]any{"type": "text", "text": text}}}
	}
	reads := func(what string, live int64, want ...int64) {
		t.Helper()
		page, err := c.Journal(t.Context(), chat, "tail", nil, 20)
		if err != nil {
			t.Fatal(err)
		}
		got := []int64{}
		for _, row := range page.Items {
			got = append(got, row.Sequence)
		}
		head, err := c.Head(t.Context(), chat)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, want) || page.Live != live || head.Live != live {
			t.Fatalf("%s: rows at %v, want %v; the end %d and %d, want %d", what, got, want, page.Live, head.Live, live)
		}
	}
	j.Submit("m 1", words("user", "Hello"))
	reads("Orca holds it", 1)
	j.HandOver("m 1")
	reads("the agent has it", 2, 2)
	since := func(at int64) []orcart.JournalItem {
		page, err := c.Journal(t.Context(), chat, "after", &orcart.HistoryCursor{Epoch: "ep-1", Sequence: at}, 20)
		if err != nil {
			t.Fatal(err)
		}
		return page.Items
	}
	if rows := since(1); len(rows) != 1 || rows[0].Sequence != 2 || rows[0].Body.Blocks[0].Text != "Hello" {
		t.Fatalf("what the hand-over brings: %+v", rows)
	}
	j.Write("a1", words("assistant", "Hi"))
	j.Accept("m 1")
	reads("answered", 4, 2, 3)

	j.Submit("m 2", words("user", "And this"))
	j.Write("a2", words("assistant", "One more thing"))
	reads("the next one is held", 6, 2, 3, 6)
	j.Reject("m 2")
	reads("the agent never got it", 7, 2, 3, 6, 7)
	if rows := since(6); len(rows) != 1 || rows[0].ItemID != "orca:m%202" {
		t.Fatalf("what the refusal brings: %+v", rows)
	}
	j.Write("orca:m 3", words("user", "Known to nobody"))
	reads("a message the page says nothing of", 8, 2, 3, 6, 7, 8)
	if bad := f.Invalid(); len(bad) != 0 {
		t.Fatalf("schema rejected %v", bad)
	}
}

// A message that waited goes back to the queue when it is stopped before the agent has it, and has a row of its own once it
// goes again. The one it left behind is on no page.
func TestJournalLeavesOutAMessageThatWaitsAgain(t *testing.T) {
	c, _, q := queueClient(t, orcart.SteerQueue)
	is := func(what string, held, waits bool, rows int) {
		t.Helper()
		page, err := c.Journal(t.Context(), chat, "tail", nil, 20)
		if err != nil {
			t.Fatal(err)
		}
		hd, err := c.Head(t.Context(), chat)
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Items) != rows || hd.Held["a"] != held || (len(hd.Queue) == 1) != waits {
			t.Fatalf("%s: %d rows, held %v, waiting %v", what, len(page.Items), hd.Held, hd.Queue)
		}
	}
	send := func() {
		t.Helper()
		if err := c.SendQueued(t.Context(), queueWrite(""), "a"); err != nil {
			t.Fatal(err)
		}
	}
	q.Run()
	q.Type("a", "Move the port")
	is("it waits", false, true, 0)
	send()
	is("Orca holds it until the turn ends", true, false, 0)
	if err := c.CancelSession(t.Context(), queueWrite("")); err != nil {
		t.Fatal(err)
	}
	is("stopped, it waits again", false, true, 0)
	send()
	is("the agent has it", false, false, 1)
}

// What a newer Orca says of its messages in another shape says nothing: the rows are read all the same.
func TestJournalReadsPastUnknownSubmissions(t *testing.T) {
	f := orcarttest.New(t)
	c := &orcart.Client{MetaPath: f.MetaPath}
	for _, submissions := range []any{nil, "none", map[string]any{"m1": "pending"}, []any{"m1"},
		[]any{map[string]any{"clientMessageId": 1, "dispatchState": "pending", "handoverRecorded": "yes"}}} {
		f.Handle("agentSession.history", func(map[string]any) any {
			return map[string]any{"ok": true, "page": map[string]any{"sessionId": chat, "epoch": "e", "submissions": submissions, "window": map[string]any{},
				"items": []any{map[string]any{"itemId": "orca:m1", "sequence": 1, "body": map[string]any{"kind": "message", "role": "user"}}}}}
		})
		if page, err := c.Journal(t.Context(), chat, "tail", nil, 20); err != nil || len(page.Items) != 1 {
			t.Errorf("submissions %v: %+v, %v", submissions, page, err)
		}
	}
}

// A journal can be unreadable for a moment while its chat goes on. A read is made once more then, a write never is.
func TestAnUnreadableJournalIsReadOnceMore(t *testing.T) {
	f := orcarttest.New(t)
	c := &orcart.Client{MetaPath: f.MetaPath}
	fails := 0
	answer := func(p map[string]any) any {
		if fails--; fails >= 0 {
			return orcarttest.Refuse("runtime_error", "agent_session_journal_unreadable")
		}
		return map[string]any{"ok": true, "page": map[string]any{"sessionId": chat, "epoch": "e", "items": []any{}, "window": map[string]any{}}}
	}
	f.Handle("agentSession.history", answer)
	f.Handle("agentSession.cancel", answer)
	for _, tc := range []struct {
		fails, calls int
		ok           bool
	}{{0, 1, true}, {1, 2, true}, {2, 2, false}} {
		f.Reset()
		fails = tc.fails
		began := time.Now()
		_, err := c.Head(t.Context(), chat)
		if n := f.Count("agentSession.history"); (err == nil) != tc.ok || n != tc.calls {
			t.Errorf("unreadable %d times: %v after %d calls in %s", tc.fails, err, n, time.Since(began))
		}
	}
	f.Reset()
	fails = 1
	if err := c.CancelSession(t.Context(), orcart.Write{SessionID: chat, OperationID: orcart.OperationID(time.Now(), ""), Fence: 1}); err == nil || f.Count("agentSession.cancel") != 1 {
		t.Errorf("a write: %v after %d calls", err, f.Count("agentSession.cancel"))
	}
}
