package orcart_test

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
)

// queueClient is a client on a fake Orca with one chat, whose history page is what its queue says.
func queueClient(t *testing.T, steering string) (*orcart.Client, *orcarttest.Fake, *orcarttest.Queue) {
	t.Helper()
	f := orcarttest.New(t)
	q := orcarttest.NewQueue(steering, nil)
	f.AnswerQueues(map[string]*orcarttest.Queue{chat: q})
	f.Handle("agentSession.history", func(map[string]any) any {
		return map[string]any{"ok": true, "page": q.Page(map[string]any{"epoch": "ep-1", "fence": 2})}
	})
	t.Cleanup(func() {
		if bad := f.Invalid(); len(bad) > 0 {
			t.Errorf("Orca's schema refused %v", bad)
		}
	})
	return &orcart.Client{MetaPath: f.MetaPath}, f, q
}

func queueWrite(key string) orcart.Write {
	return orcart.Write{SessionID: chat, Fence: 2, OperationID: orcart.OperationID(time.Now(), key)}
}

// waiting are the ids and words the chat's head lists as waiting.
func waiting(t *testing.T, c *orcart.Client) (ids, words []string) {
	t.Helper()
	hd, err := c.Head(context.Background(), chat)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range hd.Queue {
		ids = append(ids, m.ItemID)
		text := ""
		for _, b := range m.Body.Blocks {
			text += b.Text + b.Path
		}
		words = append(words, text)
	}
	return ids, words
}

// A message sent while a turn runs waits under its operation id, and the chat's head lists it beside the ones typed in
// Orca, with its pictures; what no person typed is not among them. A message at rest does not wait.
func TestSendChatSaysWhatWaits(t *testing.T) {
	c, f, q := queueClient(t, orcart.SteerInject)
	ctx := context.Background()
	if queued, err := c.SendChat(ctx, queueWrite("one"), "one", nil, false); err != nil || queued {
		t.Fatalf("a message at rest: queued %v, %v", queued, err)
	}
	w := queueWrite("two")
	for range 2 { // again after a lost answer: the same message
		if queued, err := c.SendChat(ctx, w, "two\n", []string{"/tmp/a.png"}, false); err != nil || !queued {
			t.Fatalf("a message behind a turn: queued %v, %v", queued, err)
		}
	}
	q.Mail("mail", "report from another agent")
	q.Type("typed", "three")
	ids, words := waiting(t, c)
	if !slices.Equal(ids, []string{w.OperationID, "typed"}) || !slices.Equal(words, []string{"two/tmp/a.png", "three"}) {
		t.Fatalf("waiting %v %v", ids, words)
	}
	// For the running turn: no delivery named, and Orca hands it on.
	if queued, err := c.SendChat(ctx, queueWrite("now"), "now", nil, true); err != nil || !queued {
		t.Fatalf("a message for the turn: queued %v, %v", queued, err)
	}
	if got := q.Got(); !slices.Equal(got, []string{"one", "now"}) {
		t.Fatalf("the agent got %v", got)
	}
	sends := f.Params("agentSession.send")
	if _, named := sends[len(sends)-1]["delivery"]; named || sends[1]["delivery"] != "queue-if-active" {
		t.Fatalf("delivery %v / %v", sends[1]["delivery"], sends[len(sends)-1]["delivery"])
	}
}

// A waiting message is taken out, moved and sent now; one Orca already took out for the agent stays where it went, and
// the head names it until the agent has it.
func TestQueuedMessagesAreChanged(t *testing.T) {
	c, _, q := queueClient(t, orcart.SteerQueue)
	ctx := context.Background()
	q.Run()
	for _, id := range []string{"a", "b", "c", "d"} {
		q.Type(id, "message "+id)
	}
	for _, move := range []struct {
		id, before string
		moved      bool
		want       []string
	}{
		{"d", "a", true, []string{"d", "a", "b", "c"}},
		{"d", "", true, []string{"a", "b", "c", "d"}},
		{"gone", "a", false, []string{"a", "b", "c", "d"}},
		{"a", "gone", false, []string{"a", "b", "c", "d"}},
	} {
		moved, err := c.MoveQueued(ctx, queueWrite(""), move.id, move.before)
		if ids, _ := waiting(t, c); err != nil || moved != move.moved || !slices.Equal(ids, move.want) {
			t.Fatalf("move %s before %q: %v %v, the queue is %v, want %v", move.id, move.before, moved, err, ids, move.want)
		}
	}
	for _, id := range []string{"b", "b"} { // gone the second time: it does not wait, which is what was asked
		if left, err := c.DropQueued(ctx, queueWrite(""), id); err != nil || !left {
			t.Fatalf("take out %s: %v %v", id, left, err)
		}
	}
	if err := c.SendQueued(ctx, queueWrite(""), "a"); err != nil {
		t.Fatal(err)
	}
	if ids, _ := waiting(t, c); !slices.Equal(ids, []string{"c", "d"}) {
		t.Fatalf("after sending one: waiting %v", ids)
	}
	taken := func(want map[string]bool) {
		t.Helper()
		if hd, err := c.Head(ctx, chat); err != nil || !maps.Equal(hd.Taken, want) {
			t.Fatalf("on their way %v, %v, want %v", hd, err, want)
		}
	}
	taken(map[string]bool{"a": true}) // Orca holds it until the turn ends
	q.Slow()
	q.End()
	taken(map[string]bool{"a": false}) // the agent starts the next with it
	if left, err := c.DropQueued(ctx, queueWrite(""), "a"); err != nil || left {
		t.Fatalf("take out one on its way: %v %v", left, err)
	}
	if err := c.SendQueued(ctx, queueWrite(""), "nobody"); !orcart.Refused(err) {
		t.Fatalf("send one that does not wait: %v", err)
	}
}

// A field of another shape than the one known here costs neither the chat's head nor the other messages.
func TestAQueueOfANewerOrcaIsRead(t *testing.T) {
	c, f, _ := queueClient(t, orcart.SteerInject)
	text := func(s string) map[string]any {
		return map[string]any{"kind": "message", "role": "user", "blocks": []any{map[string]any{"type": "text", "text": s}}}
	}
	odd := text("odd")
	odd["from"], odd["command"] = "somebody", []any{1}
	page := map[string]any{"epoch": "ep-1", "fence": 2, "working": true,
		"queuedMessages": []any{map[string]any{"messageId": "a", "body": odd}, 7, map[string]any{"messageId": "b", "position": "first", "body": text("plain")}},
		"submissions":    []any{map[string]any{"clientMessageId": "c", "dispatchState": "pending", "submittedAt": "now"}},
		"latestTurn":     []any{}}
	f.Handle("agentSession.history", func(map[string]any) any { return map[string]any{"ok": true, "page": page} })
	hd, err := c.Head(context.Background(), chat)
	if err != nil || !hd.Working || hd.Fence != 2 || len(hd.Taken) != 1 {
		t.Fatalf("head %+v, %v", hd, err)
	}
	if ids, words := waiting(t, c); !slices.Equal(ids, []string{"a", "b"}) || !slices.Equal(words, []string{"odd", "plain"}) {
		t.Fatalf("waiting %v %v", ids, words)
	}
	page["queuedMessages"], page["submissions"] = map[string]any{"count": 2}, "none"
	if hd, err := c.Head(context.Background(), chat); err != nil || len(hd.Queue) != 0 || len(hd.Taken) != 0 {
		t.Fatalf("head %+v, %v", hd, err)
	}
}

// Where the agent takes a message into its turn, one it was given there is on its way until the agent has read it.
func TestAMessageGivenToTheTurnIsOnItsWay(t *testing.T) {
	c, _, q := queueClient(t, orcart.SteerInject)
	q.Run()
	q.Slow()
	q.Type("a", "message a")
	if err := c.SendQueued(context.Background(), queueWrite(""), "a"); err != nil {
		t.Fatal(err)
	}
	if hd, err := c.Head(context.Background(), chat); err != nil || !hd.Working || len(hd.Queue) != 0 || !maps.Equal(hd.Taken, map[string]bool{"a": true}) {
		t.Fatalf("given to the turn: %+v, %v", hd, err)
	}
	q.Arrive()
	if hd, err := c.Head(context.Background(), chat); err != nil || len(hd.Taken) != 0 {
		t.Fatalf("read: %+v, %v", hd, err)
	}
}
