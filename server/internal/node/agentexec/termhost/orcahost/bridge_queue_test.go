package orcahost_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// testClock is a race-free controlled clock for bridge queue tests.
type testClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	c.at = c.at.Add(d)
	c.mu.Unlock()
}

// ranBridge is a bridge running against the fake Orca, seen from the node's end of its connection: the rows it last
// pushed, and all it ever pushed of a chat.
type ranBridge struct {
	peer  *rpc.Peer
	clock *testClock
	mu    sync.Mutex
	rows  map[string]*orcawire.SessionRow
	told  map[string][]orcawire.SessionRow
}

// advance moves the bridge's controlled clock forward by d.
func (r *ranBridge) advance(d time.Duration) { r.clock.advance(d) }

// runBridge runs a bridge on the fake Orca that refreshes every poll, driven by a controlled clock.
func runBridge(t *testing.T, o *orcaisotest.Chats, poll time.Duration) *ranBridge {
	t.Helper()
	clock := &testClock{at: time.UnixMilli(1795756224333)}
	r := runBridgeWithClock(t, &orcart.Client{MetaPath: o.Fake.MetaPath}, &bookBridgeLocal{book: orca.OpenBook("")}, poll, clock)
	t.Cleanup(func() {
		if bad := o.Fake.Invalid(); len(bad) > 0 {
			t.Errorf("Orca's schema refused %v", bad)
		}
	})
	return r
}

// runBridgeOn runs one on the Orca behind client with the real wall clock (used by isolated real-Orca tests).
func runBridgeOn(t *testing.T, client *orcart.Client, local orcahost.BridgeLocal, poll time.Duration) *ranBridge {
	t.Helper()
	return runBridgeWithClock(t, client, local, poll, nil)
}

func runBridgeWithClock(t *testing.T, client *orcart.Client, local orcahost.BridgeLocal, poll time.Duration, clock *testClock) *ranBridge {
	t.Helper()
	bridgeEnd, nodeEnd := net.Pipe()
	ctx, cancel := context.WithCancel(t.Context())
	r := &ranBridge{peer: rpc.New("n", nodeEnd), clock: clock, told: map[string][]orcawire.SessionRow{}}
	r.peer.OnRequest = func(context.Context, string, json.RawMessage) (any, error) { return map[string]any{"ok": true}, nil }
	r.peer.OnEvent = func(event string, params json.RawMessage) {
		var push struct {
			Sessions []*orcawire.SessionRow `json:"sessions"`
		}
		if event != "runtime.sessions" || json.Unmarshal(params, &push) != nil {
			return
		}
		r.mu.Lock()
		defer r.mu.Unlock()
		r.rows = map[string]*orcawire.SessionRow{}
		for _, row := range push.Sessions {
			id := string(row.SessionID)
			r.rows[id], r.told[id] = row, append(r.told[id], *row)
		}
	}
	nodeDone, bridgeDone := make(chan error, 1), make(chan error, 1)
	go func() { nodeDone <- r.peer.Serve(ctx, nodeEnd) }()
	bridge := orcahost.NewBridge(client, bridgeEnd, local, t.Logf)
	if clock != nil {
		orcahost.SetClockForTest(bridge, clock.now)
	}
	go func() { bridgeDone <- bridge.Run(ctx, "test", "inst", poll, poll, time.Hour) }()
	t.Cleanup(func() {
		cancel()
		_ = bridgeEnd.Close()
		_ = nodeEnd.Close()
		<-bridgeDone
		<-nodeDone
	})
	return r
}

func (r *ranBridge) row(id string) orcawire.SessionRow {
	r.mu.Lock()
	defer r.mu.Unlock()
	if row := r.rows[id]; row != nil {
		return *row
	}
	return orcawire.SessionRow{}
}

// shows waits for the chat's row to list exactly want as waiting.
func (r *ranBridge) shows(t *testing.T, id string, want ...string) orcawire.SessionRow {
	t.Helper()
	var row orcawire.SessionRow
	waitUntil(t, strings.Join(want, ", ")+" listed as waiting", func() bool {
		row = r.row(id)
		return row.SessionID != "" && slices.Equal(row.Queued, want)
	})
	return row
}

// ask is a call from the node: its answer as JSON, or its refusal's code and reason ("code/reason").
func (r *ranBridge) ask(t *testing.T, method string, params map[string]any) (answer, refused string) {
	t.Helper()
	var out json.RawMessage
	err := r.peer.Call(t.Context(), method, params, &out)
	var re *rpc.Error
	if errors.As(err, &re) {
		var data struct{ Reason, Detail string }
		_ = json.Unmarshal(re.Data, &data)
		return "", strings.TrimRight(re.Code+"/"+data.Reason+"/"+data.Detail, "/")
	}
	if err != nil {
		t.Fatalf("%s: %v", method, err)
	}
	return string(out), ""
}

const codexChat = orcaisotest.CodexID // the Codex chat's Persona session id too

// A message sent while the chat works answers queued and is listed on its row, with those typed in Orca's own window;
// mail no person typed is not. It leaves the list as Orca takes it out for the agent, however long that says nothing: the
// chat, Orca's journal, shows it from then on, and the row's rev moves with it so the apps read it.
func TestOrcaChatListsWhatWaits(t *testing.T) {
	o := orcaisotest.NewChats(t)
	q := o.Queue(codexChat, orcart.SteerInject)
	r := runBridge(t, o, 20*time.Millisecond)
	r.shows(t, codexChat)
	if answer, refused := r.ask(t, "session.send", map[string]any{"session_id": codexChat, "text": "first", "client_msg_id": "m-1"}); answer != `{"ok":true}` {
		t.Fatalf("a message at rest answers %s %q", answer, refused)
	}
	waitUntil(t, "the chat works", func() bool { return r.row(codexChat).Status == proto.StatusWorking })
	if answer, _ := r.ask(t, "session.send", map[string]any{"session_id": codexChat, "text": "second", "client_msg_id": "m-2"}); answer != `{"ok":true,"queued":true}` {
		t.Fatalf("a message behind a turn answers %s", answer)
	}
	q.Type("typed", "", "/tmp/shot.png")
	q.Mail("mail", "report from another agent")
	before := r.shows(t, codexChat, "second", "")
	if c := before.Capabilities; c.QueueEdit != orcawire.CapOfferInherit || c.QueueSendNow != orcawire.CapOfferInherit {
		t.Fatalf("the row takes the queue's actions away: %+v", c)
	}

	q.Slow()
	q.End()
	if after := r.shows(t, codexChat, ""); after.Rev <= before.Rev {
		t.Fatalf("rev %d, then %d once the message went in", before.Rev, after.Rev)
	}
	if items, _ := r.ask(t, "session.items", map[string]any{"session_id": codexChat}); strings.Count(items, `"text":"second"`) != 1 {
		t.Fatalf("the chat does not show the message once: %s", items)
	}
	if _, refused := r.ask(t, "session.queue.edit", map[string]any{"session_id": codexChat, "keep": []int{1}}); refused != "queue_changed/orca_queue_changed" {
		t.Fatalf("taking it back answers %q", refused)
	}
}

// Between two turns Orca's row says for a moment that the chat is done, while the next waiting message is already on its
// way to the agent. The chat goes on working: it is not told as finished, and the turn is not one to mark as read, also
// when the person reads along in Orca. The last turn's end is.
func TestOrcaChatWorksOnBetweenQueuedTurns(t *testing.T) {
	for _, tc := range []struct {
		session, id string
		reads       bool
		ends        string
	}{{codexChat, codexChat, false, proto.StatusDone}, {codexChat, codexChat, true, proto.StatusIdle},
		{orcaisotest.ChatID, orcaisotest.ChatUUID, false, proto.StatusDone}, {orcaisotest.ChatID, orcaisotest.ChatUUID, true, proto.StatusIdle}} {
		t.Run(fmt.Sprintf("%s read in Orca %v", tc.session, tc.reads), func(t *testing.T) {
			id := tc.id
			o := orcaisotest.NewChats(t)
			o.ReadInOrca(tc.reads)
			q := o.Queue(tc.session, orcart.SteerInject)
			q.Run()
			q.Type("a", "one")
			q.Slow()
			q.Lag()
			r := runBridge(t, o, 20*time.Millisecond)
			r.shows(t, id, "one")
			q.End()
			r.shows(t, id)
			polls := o.Fake.Count("worktree.ps")
			waitUntil(t, "a few refreshes", func() bool { return o.Fake.Count("worktree.ps") >= polls+5 })
			r.mu.Lock()
			for _, row := range r.told[id] {
				if row.Status != proto.StatusWorking || row.RuntimeReadTurn != "" {
					t.Errorf("the chat was told as %s, its turn to read %q", row.Status, row.RuntimeReadTurn)
				}
			}
			r.mu.Unlock()
			q.Arrive()
			q.End()
			waitUntil(t, "the chat "+tc.ends, func() bool { return r.row(id).Status == tc.ends })
			if turn := r.row(id).RuntimeReadTurn; (turn == "") != tc.reads {
				t.Fatalf("the finished turn to read is %q", turn)
			}
		})
	}
}

// A Claude chat's content is Claude's transcript. It has a message that starts a turn as soon as Orca hands it over, so
// that one leaves the list then, not while Orca holds it; one given to the running turn is there only when Claude gets to
// it, and stays listed until then, too late to be taken back.
func TestOrcaClaudeChatListsWhatClaudeHasNotRead(t *testing.T) {
	const id = orcaisotest.ChatUUID
	o := orcaisotest.NewChats(t)
	q := o.Queue(orcaisotest.ChatID, orcart.SteerInject)
	q.Slow()
	q.Run()
	q.Type("a", "one")
	q.Type("b", "two")
	r := runBridge(t, o, 20*time.Millisecond)
	r.shows(t, id, "one", "two")
	if answer, refused := r.ask(t, "session.queue.send_now", map[string]any{"session_id": id}); answer != `{"sent":true}` {
		t.Fatalf("answers %s %q", answer, refused)
	}
	polls := o.Fake.Count("agentSession.history")
	waitUntil(t, "a few more reads", func() bool { return o.Fake.Count("agentSession.history") >= polls+4 })
	r.shows(t, id, "one", "two")
	if _, refused := r.ask(t, "session.queue.edit", map[string]any{"session_id": id, "keep": []int{1}}); refused != "queue_taken/orca_queue_taken" {
		t.Fatalf("taking it back answers %q", refused)
	}
	q.Arrive()
	r.shows(t, id, "two")
	q.Type("c", "three")
	q.End() // the next starts a turn
	r.shows(t, id, "three")
	if got := q.Got(); !slices.Equal(got, []string{"one"}) {
		t.Fatalf("the agent has read %v", got)
	}
	q.Arrive()
	q.Hold()
	q.End()
	polls = o.Fake.Count("agentSession.history")
	waitUntil(t, "a few more reads", func() bool { return o.Fake.Count("agentSession.history") >= polls+4 })
	r.shows(t, id, "three")
	q.Arrive()
	r.shows(t, id)
}

// While Orca holds a message for an agent that starts, a chat that is Orca's journal does not show it and its row lists it,
// too late to be taken back. A stop has it wait again, and what that leaves in the journal shows nowhere; sent again it is
// in the chat once.
func TestOrcaChatListsWhatOrcaHolds(t *testing.T) {
	o := orcaisotest.NewChats(t)
	q := o.Queue(codexChat, orcart.SteerQueue)
	q.Hold()
	q.Run()
	q.Type("a", "first")
	q.Type("b", "second")
	r := runBridge(t, o, 20*time.Millisecond)
	stays := func(what, chat string, listed ...string) {
		t.Helper()
		polls := o.Fake.Count("worktree.ps")
		waitUntil(t, "a few refreshes", func() bool { return o.Fake.Count("worktree.ps") >= polls+4 })
		r.shows(t, codexChat, listed...)
		answer, _ := r.ask(t, "session.items", map[string]any{"session_id": codexChat, "turns": 10})
		var page struct{ Items []proto.Item }
		if err := json.Unmarshal([]byte(answer), &page); err != nil {
			t.Fatal(err)
		}
		texts := []string{}
		for _, it := range page.Items {
			texts = append(texts, it.Text)
		}
		if shown := strings.Join(texts, " "); shown != chat {
			t.Fatalf("%s: the chat shows %q, want %q", what, shown, chat)
		}
	}
	r.shows(t, codexChat, "first", "second")
	q.End()
	stays("Orca holds the first", "", "first", "second")
	if _, refused := r.ask(t, "session.queue.edit", map[string]any{"session_id": codexChat, "keep": []int{1}}); refused != "queue_taken/orca_queue_taken" {
		t.Fatalf("taking it back answers %q", refused)
	}
	q.Arrive()
	stays("the agent has it", "first", "second")
	q.End()
	stays("Orca holds the second", "first", "second")
	stop(t, o)
	stays("it waits again", "first", "second")
	if answer, refused := r.ask(t, "session.queue.send_now", map[string]any{"session_id": codexChat}); answer != `{"sent":true}` {
		t.Fatalf("sent again it answers %s %q", answer, refused)
	}
	q.Arrive()
	stays("the agent has both", "first second")
}

// Editing the queue takes messages out and moves the others, and answers with the queue as it was and its pictures. It
// changes nothing when the queue is not the one the row showed.
func TestOrcaChatQueueEdit(t *testing.T) {
	o := orcaisotest.NewChats(t)
	q := o.Queue(codexChat, orcart.SteerInject)
	q.Run()
	for _, id := range []string{"a", "b", "c", "d"} {
		q.Type(id, "message "+id)
	}
	q.Type("e", "look", "/tmp/1.png", "/tmp/2.png")
	q.Mail("mail", "report from another agent")
	stop(t, o) // Orca pauses the queue: nothing moves it by itself
	all := []string{"message a", "message b", "message c", "message d", "look"}
	r := runBridge(t, o, time.Hour) // nothing is read again unless something here asks for it
	r.shows(t, codexChat, all...)

	edit := func(keep []int, more map[string]any) (string, string) {
		t.Helper()
		params := map[string]any{"session_id": codexChat, "keep": keep}
		for k, v := range more {
			params[k] = v
		}
		return r.ask(t, "session.queue.edit", params)
	}
	for _, bad := range []struct {
		keep []int
		more map[string]any
	}{{nil, nil}, {[]int{0, 0}, nil}, {[]int{5}, nil}, {[]int{-1}, nil}, {[]int{0}, map[string]any{"expected_queue": all[1:]}}} {
		if _, refused := edit(bad.keep, bad.more); refused != "queue_changed/orca_queue_changed" {
			t.Fatalf("keep %v %v answers %q", bad.keep, bad.more, refused)
		}
	}
	// The last one goes first: one move, nothing taken out.
	answer, refused := edit([]int{4, 0, 1, 2, 3}, map[string]any{"expected_queue": all})
	want := `{"queue":["message a","message b","message c","message d","look"],` +
		`"images":[null,null,null,null,[{"mime":"image/png","data":"/tmp/1.png"},{"mime":"image/png","data":"/tmp/2.png"}]]}`
	if refused != "" || answer != want {
		t.Fatalf("reorder answers %s %q, want %s", answer, refused, want)
	}
	if n := o.Fake.Count("agentSession.queuedMessageMove"); n != 1 {
		t.Fatalf("%d moves for one", n)
	}
	r.shows(t, codexChat, "look", "message a", "message b", "message c", "message d")
	// Right after a reorder, an edit without expected_queue is refused until the new row has settled.
	if _, refused = edit([]int{0, 1, 3, 4}, nil); refused != "queue_changed/orca_queue_changed" {
		t.Fatalf("unsettled edit right after reorder answers %q", refused)
	}
	r.advance(orcahost.QueueSettleWindowForTest())
	if answer, refused = edit([]int{0, 1, 3, 4}, nil); refused != "" || !strings.Contains(answer, `"message b"`) {
		t.Fatalf("take one back answers %s %q", answer, refused)
	}
	r.shows(t, codexChat, "look", "message a", "message c", "message d")

	q.Withdraw("a") // in Orca's own window, which the row does not show yet
	if _, refused = edit([]int{0, 1, 2}, nil); refused != "queue_changed/orca_queue_changed" {
		t.Fatalf("an edit of a queue that changed answers %q", refused)
	}
	if got := q.Waiting(); !slices.Equal(got, []string{"look /tmp/1.png /tmp/2.png", "message c", "message d", "report from another agent"}) {
		t.Fatalf("it left %v", got)
	}
	r.shows(t, codexChat, "look", "message c", "message d") // the refusal has the row read again
	r.advance(orcahost.QueueSettleWindowForTest())
	if _, refused = edit([]int{}, nil); refused != "" {
		t.Fatalf("clearing the queue answers %q", refused)
	}
	r.shows(t, codexChat)
	if _, refused = edit([]int{}, nil); refused != "nothing_queued/nothing_queued" {
		t.Fatalf("an empty queue answers %q", refused)
	}
}

// A queue that moves on while it is edited costs no message: the kept ones change places first, and when one of them is
// gone by then, none is taken out.
func TestOrcaChatQueueEditTakesNothingOutOfAQueueThatMovedOn(t *testing.T) {
	o := orcaisotest.NewChats(t)
	q := o.Queue(codexChat, orcart.SteerInject)
	q.Run()
	for _, id := range []string{"a", "b", "c"} {
		q.Type(id, "message "+id)
	}
	o.Fake.Handle("agentSession.queuedMessageMove", func(p map[string]any) any {
		return map[string]any{"ok": true, "value": map[string]any{"messageId": p["messageId"], "status": "stale"}}
	})
	r := runBridge(t, o, 20*time.Millisecond)
	r.shows(t, codexChat, "message a", "message b", "message c")
	if _, refused := r.ask(t, "session.queue.edit", map[string]any{"session_id": codexChat, "keep": []int{2, 1}}); refused != "queue_changed/orca_queue_changed" {
		t.Fatalf("answers %q", refused)
	}
	if n := o.Fake.Count("agentSession.queuedMessageMove"); n != 1 {
		t.Fatalf("%d moves attempted, want 1 (first row should reach move)", n)
	}
	if n := o.Fake.Count("agentSession.queuedMessageDelete"); n != 0 || len(q.Waiting()) != 3 {
		t.Fatalf("%d taken out, %v wait", n, q.Waiting())
	}
}

// Once an edit has taken one message out it hands the queue over, whatever becomes of the others: here the agent gets the
// second just then. When Orca's answer gets lost it asks again, as the same operation.
func TestOrcaChatQueueEditHandsOverWhatItTookOut(t *testing.T) {
	o := orcaisotest.NewChats(t)
	q := o.Queue(codexChat, orcart.SteerInject)
	q.Run()
	for _, id := range []string{"a", "b", "c", "d"} {
		q.Type(id, "message "+id)
	}
	r := runBridge(t, o, 20*time.Millisecond)
	r.shows(t, codexChat, "message a", "message b", "message c", "message d")
	q.Next(1, q.End, false) // the turn ends between the first message taken out and the second
	if answer, refused := r.ask(t, "session.queue.edit", map[string]any{"session_id": codexChat, "keep": []int{2, 3}}); answer != `{"queue":["message a","message b","message c","message d"]}` {
		t.Fatalf("answers %s %q", answer, refused)
	}
	if got, waits := q.Got(), q.Waiting(); !slices.Equal(got, []string{"message b"}) || !slices.Equal(waits, []string{"message c", "message d"}) {
		t.Fatalf("the agent got %v, %v wait", got, waits)
	}
	r.shows(t, codexChat, "message c", "message d")
	r.advance(orcahost.QueueSettleWindowForTest())
	q.Next(0, nil, true)
	if answer, refused := r.ask(t, "session.queue.edit", map[string]any{"session_id": codexChat, "keep": []int{1}}); answer != `{"queue":["message c","message d"]}` {
		t.Fatalf("after a lost answer it says %s %q", answer, refused)
	}
	r.shows(t, codexChat, "message d")
	drops := o.Fake.Params("agentSession.queuedMessageDelete")
	last, before := drops[len(drops)-1]["envelope"].(map[string]any), drops[len(drops)-2]["envelope"].(map[string]any)
	if len(drops) != 4 || last["clientOperationId"] != before["clientOperationId"] {
		t.Fatalf("taken out by %v", drops)
	}
}

// A message too long for a page stays one, and whole: in the list of those that wait, and when it is taken back to be
// written again. A rewind finds it by all of its words and by those a page shows, and hands back all of them either way.
func TestOrcaChatLongMessageStaysWhole(t *testing.T) {
	long := strings.Repeat("Every word of this line counts.\n", 1000) + "So does the last one."
	o := orcaisotest.NewChats(t)
	q := o.Queue(codexChat, orcart.SteerInject)
	q.Run()
	q.Type("a", long)
	r := runBridge(t, o, 20*time.Millisecond)
	r.shows(t, codexChat, long)
	var taken struct{ Queue []string }
	answer, refused := r.ask(t, "session.queue.edit", map[string]any{"session_id": codexChat, "keep": []int{}, "expected_queue": []string{long}})
	if _ = json.Unmarshal([]byte(answer), &taken); !slices.Equal(taken.Queue, []string{long}) {
		t.Fatalf("taken back it is %d messages in %d bytes, %q", len(taken.Queue), len(answer), refused)
	}

	q.Type("b", long)
	q.End()
	o.Fake.Handle("agentSession.rewind", func(map[string]any) any { return map[string]any{"ok": true, "value": map[string]any{}} })
	var page struct{ Items []proto.Item }
	answer, _ = r.ask(t, "session.items", map[string]any{"session_id": codexChat})
	if _ = json.Unmarshal([]byte(answer), &page); len(page.Items) != 1 || page.Items[0].FullSize != len(long) || len(page.Items[0].Text) >= len(long) {
		t.Fatalf("the page has %d items in %d bytes", len(page.Items), len(answer))
	}
	for i, prompt := range []string{long, page.Items[0].Text} {
		var back struct{ Prompt string }
		answer, refused = r.ask(t, "session.rewind", map[string]any{"session_id": codexChat, "prompt": prompt, "occurrence": 1, "prompts_after": 0})
		if _ = json.Unmarshal([]byte(answer), &back); back.Prompt != long || o.Fake.Count("agentSession.rewind") != i+1 {
			t.Fatalf("a rewind by %d of %d bytes hands back %d, %q", len(prompt), len(long), len(back.Prompt), refused)
		}
	}
}

// stop is Stop pressed in the Codex chat.
func stop(t *testing.T, o *orcaisotest.Chats) {
	t.Helper()
	w := orcart.Write{SessionID: codexChat, Fence: 3, OperationID: orcart.OperationID(time.Now(), "")}
	if err := (&orcart.Client{MetaPath: o.Fake.MetaPath}).CancelSession(t.Context(), w); err != nil {
		t.Fatal(err)
	}
}

// Send now sends the first waiting message and leaves the rest in order: into the running turn where the agent takes a
// message there; else after stopping the turn, which Orca would let end first. A queue Orca paused goes on.
func TestOrcaChatSendsTheNextNow(t *testing.T) {
	for _, tc := range []struct {
		name, steering string
		paused         bool
		stops          int
	}{{"into the turn", orcart.SteerInject, false, 0}, {"after a stop", orcart.SteerQueue, false, 1}, {"an Orca that does not say", "", false, 1},
		{"paused", orcart.SteerQueue, true, 0}} {
		t.Run(tc.name, func(t *testing.T) {
			o := orcaisotest.NewChats(t)
			q := o.Queue(codexChat, tc.steering)
			q.Run()
			q.Mail("mail", "report from another agent")
			q.Type("a", "one")
			q.Type("b", "two")
			if tc.paused {
				stop(t, o)
				o.Fake.Reset()
			}
			r := runBridge(t, o, 20*time.Millisecond)
			r.shows(t, codexChat, "one", "two")
			if answer, refused := r.ask(t, "session.queue.send_now", map[string]any{"session_id": codexChat}); answer != `{"sent":true}` {
				t.Fatalf("answers %s %q", answer, refused)
			}
			if got := q.Got(); !slices.Equal(got, []string{"one"}) || o.Fake.Count("agentSession.cancel") != tc.stops {
				t.Fatalf("the agent got %v after %d stops", got, o.Fake.Count("agentSession.cancel"))
			}
			r.shows(t, codexChat, "two")
			if !q.Working() {
				t.Fatal("the chat does not work")
			}
			q.End()
			q.End()
			waitUntil(t, "the rest in order", func() bool {
				return slices.Equal(q.Got(), []string{"one", "report from another agent", "two"})
			})
			r.shows(t, codexChat)
			if _, refused := r.ask(t, "session.queue.send_now", map[string]any{"session_id": codexChat}); refused != "nothing_queued/nothing_queued" {
				t.Fatalf("an empty queue answers %q", refused)
			}
		})
	}
}

// While the message sent now is still on its way, sending the next, or one for the turn, stops nothing: a stop would put it
// back in the queue. With nothing behind it there is nothing more to do. Those Orca holds stay listed until the agent has
// them.
func TestOrcaChatStopsNothingForAMessageOnItsWay(t *testing.T) {
	o := orcaisotest.NewChats(t)
	q := o.Queue(codexChat, orcart.SteerQueue)
	q.Run()
	q.Type("a", "one")
	q.Type("b", "two")
	q.Hold()
	r := runBridge(t, o, 20*time.Millisecond)
	r.shows(t, codexChat, "one", "two")
	for range 3 { // the first, the second, and with none left
		if answer, refused := r.ask(t, "session.queue.send_now", map[string]any{"session_id": codexChat}); answer != `{"sent":true}` {
			t.Fatalf("answers %s %q", answer, refused)
		}
	}
	if waits := q.Waiting(); len(waits) != 0 {
		t.Fatalf("%v still wait", waits)
	}
	if answer, refused := r.ask(t, "session.send", map[string]any{"session_id": codexChat, "text": "three", "client_msg_id": "m-1", "steer": true}); answer != `{"ok":true,"queued":true}` {
		t.Fatalf("a steer answers %s %q", answer, refused)
	}
	r.shows(t, codexChat, "one", "two", "three")
	if stops, sent := o.Fake.Count("agentSession.cancel"), o.Fake.Count("agentSession.queuedMessageSend"); stops != 1 || sent != 2 {
		t.Fatalf("%d stops and %d sent for two messages", stops, sent)
	}
	q.Arrive()
	if got := q.Got(); !slices.Equal(got, []string{"one", "two"}) {
		t.Fatalf("the agent got %v", got)
	}
	r.shows(t, codexChat, "three")
}

// A message sent to a chat at rest is on its way until the agent has it, and a stop would keep it from the agent for good
// while the chat shows it. One meant for the running turn stops nothing then, and goes after it. The person's own stop does
// that, and the message sent again does not answer as if it went.
func TestOrcaChatSteerRightAfterAMessageAtRest(t *testing.T) {
	o := orcaisotest.NewChats(t)
	q := o.Queue(codexChat, orcart.SteerQueue)
	q.Hold()
	r := runBridge(t, o, 20*time.Millisecond)
	r.shows(t, codexChat)
	send := func(text string, steer bool, want string) {
		t.Helper()
		if answer, refused := r.ask(t, "session.send", map[string]any{"session_id": codexChat, "text": text, "client_msg_id": "m-" + text, "steer": steer}); answer+refused != want {
			t.Fatalf("%q answers %s %q, want %s", text, answer, refused, want)
		}
	}
	send("one", false, `{"ok":true}`)
	send("two", true, `{"ok":true,"queued":true}`)
	if n := o.Fake.Count("agentSession.cancel"); n != 0 {
		t.Fatalf("%d stops", n)
	}
	q.Arrive()
	q.End()
	q.Arrive()
	q.End()
	if got := q.Got(); !slices.Equal(got, []string{"one", "two"}) {
		t.Fatalf("the agent got %v", got)
	}
	send("three", false, `{"ok":true}`)
	if _, refused := r.ask(t, "session.interrupt", map[string]any{"session_id": codexChat}); refused != "" {
		t.Fatal(refused)
	}
	send("three", false, "unknown/orca_unknown")
	if got, cut := q.Got(), q.Cut(); !slices.Equal(got, []string{"one", "two"}) || !slices.Equal(cut, []string{"three"}) {
		t.Fatalf("the agent got %v, the stop kept %v", got, cut)
	}
}

// While the turn waits on the user's answer, Orca sends nothing ahead of it: the refusal says so in its words, and
// nothing is stopped. A steer waits too.
func TestOrcaChatThatAsksKeepsItsQueue(t *testing.T) {
	o := orcaisotest.NewChats(t)
	q := o.Queue(codexChat, orcart.SteerQueue)
	q.Ask("request-1")
	q.Type("a", "one")
	r := runBridge(t, o, 20*time.Millisecond)
	r.shows(t, codexChat, "one")
	if _, refused := r.ask(t, "session.queue.send_now", map[string]any{"session_id": codexChat}); refused != "refused/orca_refused/Answer the pending request before sending this message." {
		t.Fatalf("answers %q", refused)
	}
	if answer, refused := r.ask(t, "session.send", map[string]any{"session_id": codexChat, "text": "two", "client_msg_id": "m-1", "steer": true}); answer != `{"ok":true,"queued":true}` {
		t.Fatalf("a steer answers %s %q", answer, refused)
	}
	if o.Fake.Count("agentSession.cancel") != 0 || len(q.Got()) != 0 {
		t.Fatalf("stopped %d times, the agent got %v", o.Fake.Count("agentSession.cancel"), q.Got())
	}
	r.shows(t, codexChat, "one", "two")
}

// A message sent for the running turn goes into it where the agent takes one, ahead of what waits; else the turn is
// stopped and the message starts the next, also on an Orca that does not say. The same message again is the same
// operation with the same payload, whatever the chat does by then.
func TestOrcaChatSteer(t *testing.T) {
	for _, tc := range []struct {
		steering string
		stops    int
		delivery any
	}{{orcart.SteerInject, 0, nil}, {orcart.SteerQueue, 1, "queue-if-active"}, {"", 1, "queue-if-active"}} {
		t.Run("steering "+tc.steering, func(t *testing.T) {
			o := orcaisotest.NewChats(t)
			q := o.Queue(codexChat, tc.steering)
			q.Run()
			r := runBridge(t, o, 20*time.Millisecond)
			waitUntil(t, "the chat works", func() bool { return r.row(codexChat).Status == proto.StatusWorking })
			for range 2 {
				answer, refused := r.ask(t, "session.send", map[string]any{"session_id": codexChat, "text": "shorter, please", "client_msg_id": "m-1", "steer": true})
				if answer != `{"ok":true}` {
					t.Fatalf("answers %s %q", answer, refused)
				}
				if got := q.Got(); !slices.Equal(got, []string{"shorter, please"}) || !q.Working() || o.Fake.Count("agentSession.cancel") != tc.stops {
					t.Fatalf("the agent got %v after %d stops", got, o.Fake.Count("agentSession.cancel"))
				}
			}
			sends := o.Fake.Params("agentSession.send")
			first, again := sends[0]["envelope"].(map[string]any), sends[1]["envelope"].(map[string]any)
			if len(sends) != 2 || sends[0]["delivery"] != tc.delivery || first["clientOperationId"] != again["clientOperationId"] ||
				first["payloadFingerprint"] != again["payloadFingerprint"] {
				t.Fatalf("sends %v", sends)
			}
		})
	}
}

// An Orca without the queue's methods keeps today's behavior: messages go in as before, the row offers no queue actions
// and lists nothing, and its chats are not read more often. A chat closed in Orca offers none either.
func TestOrcaChatWithoutAQueue(t *testing.T) {
	o := orcaisotest.NewChats(t)
	q := o.Queue(codexChat, "")
	o.Fake.SetStatus(map[string]any{"capabilities": orcaisotest.ControlsCaps})
	q.Run()
	q.Type("a", "one")
	r := runBridge(t, o, 20*time.Millisecond)
	waitUntil(t, "the chat works", func() bool { return r.row(codexChat).Status == proto.StatusWorking })
	row := r.row(codexChat)
	if c := row.Capabilities; len(row.Queued) != 0 || c.QueueEdit != orcawire.CapNotOffered || c.QueueSendNow != orcawire.CapNotOffered {
		t.Fatalf("the row %+v %+v", row, c)
	}
	reads, polls := o.Fake.Count("agentSession.history"), o.Fake.Count("worktree.ps")
	waitUntil(t, "a few refreshes", func() bool { return o.Fake.Count("worktree.ps") >= polls+5 })
	if n := o.Fake.Count("agentSession.history"); n != reads {
		t.Fatalf("%d more reads of the chats' history", n-reads)
	}
	for method, want := range map[string]string{"session.queue.edit": "queue_edit_unsupported/queue_edit_unsupported",
		"session.queue.send_now": "send_now_unsupported/send_now_unsupported"} {
		if _, refused := r.ask(t, method, map[string]any{"session_id": codexChat, "keep": []int{}}); refused != want {
			t.Errorf("%s answers %q", method, refused)
		}
	}
	o.With(func(o *orcaisotest.Chats) { o.Claude = false })
	waitUntil(t, "the Claude chat closed", func() bool { return r.row(orcaisotest.ChatUUID).Status == proto.StatusOffline })
	if c := r.row(orcaisotest.ChatUUID).Capabilities; c.QueueEdit != orcawire.CapNotOffered || c.QueueSendNow != orcawire.CapNotOffered {
		t.Fatalf("a closed chat offers %+v", c)
	}
	if _, refused := r.ask(t, "session.queue.send_now", map[string]any{"session_id": orcaisotest.ChatUUID}); refused != "unsupported/orca_closed" {
		t.Errorf("a closed chat answers %q", refused)
	}
}

// Only the chats that work are read at each refresh; one at rest whose queue is empty costs nothing more than before.
func TestOrcaChatsAtRestAreNotReadForTheirQueue(t *testing.T) {
	o := orcaisotest.NewChats(t)
	q := o.Queue(codexChat, orcart.SteerInject)
	o.Queue(orcaisotest.ChatID, orcart.SteerInject)
	r := runBridge(t, o, 20*time.Millisecond)
	waitUntil(t, "the chats listed", func() bool { return r.row(codexChat).Status == proto.StatusDone })
	reads := func(refreshes int) int {
		t.Helper()
		was, polls := o.Fake.Count("agentSession.history"), o.Fake.Count("worktree.ps")
		waitUntil(t, "a few refreshes", func() bool { return o.Fake.Count("worktree.ps") >= polls+refreshes })
		return o.Fake.Count("agentSession.history") - was
	}
	if n := reads(5); n != 0 {
		t.Fatalf("%d reads for two chats at rest", n)
	}
	q.Run()
	waitUntil(t, "the chat works", func() bool { return r.row(codexChat).Status == proto.StatusWorking })
	if n := reads(5); n < 4 || n > 8 {
		t.Fatalf("%d reads in 5 refreshes for one working chat", n)
	}
}

// Issue #41561: when a refresh just replaced the queue ids on the row and an app still holding the old row sends an
// edit without expected_queue, the bridge refuses it with queue_changed instead of touching another message.
func TestOrcaChatQueueEditRefusesStaleRow(t *testing.T) {
	t.Run("shifted indexes after head leaves and tail arrives", func(t *testing.T) {
		o := orcaisotest.NewChats(t)
		q := o.Queue(codexChat, orcart.SteerInject)
		q.Run()
		q.Type("a", "A")
		q.Type("b", "B")
		r := runBridge(t, o, 20*time.Millisecond)
		r.shows(t, codexChat, "A", "B")

		// Agent takes A and someone queues C; the bridge refreshes to [B, C], while the app still shows [A, B].
		q.End()
		q.Type("c", "C")
		r.shows(t, codexChat, "B", "C")

		// App withdraws "A" (keep: [1]) from the old row without expected_queue: must NOT withdraw B.
		if _, refused := r.ask(t, "session.queue.edit", map[string]any{"session_id": codexChat, "keep": []int{1}}); refused != "queue_changed/orca_queue_changed" {
			t.Fatalf("stale edit answers %q, want queue_changed/orca_queue_changed", refused)
		}
		if got := q.Waiting(); !slices.Equal(got, []string{"B", "C"}) {
			t.Fatalf("stale edit touched the queue: %v", got)
		}
		// Still refused just before the settle window expires, even after refreshes of the unchanged row.
		r.advance(orcahost.QueueSettleWindowForTest() - time.Millisecond)
		polls := o.Fake.Count("worktree.ps")
		waitUntil(t, "unchanged refreshes", func() bool { return o.Fake.Count("worktree.ps") >= polls+2 })
		if _, refused := r.ask(t, "session.queue.edit", map[string]any{"session_id": codexChat, "keep": []int{1}}); refused != "queue_changed/orca_queue_changed" {
			t.Fatalf("edit 1ms before settle answers %q", refused)
		}
		// An edit that names expected_queue is judged by its texts immediately.
		if answer, refused := r.ask(t, "session.queue.edit", map[string]any{
			"session_id": codexChat, "keep": []int{1}, "expected_queue": []string{"B", "C"},
		}); refused != "" || answer != `{"queue":["B","C"]}` {
			t.Fatalf("verified edit answers %s %q", answer, refused)
		}
		r.shows(t, codexChat, "C")
		// Once the settle window passes, an edit without expected_queue succeeds.
		r.advance(orcahost.QueueSettleWindowForTest())
		if answer, refused := r.ask(t, "session.queue.edit", map[string]any{"session_id": codexChat, "keep": []int{}}); refused != "" || answer != `{"queue":["C"]}` {
			t.Fatalf("settled edit answers %s %q", answer, refused)
		}
	})

	t.Run("appended tail not dropped by stale row edit", func(t *testing.T) {
		o := orcaisotest.NewChats(t)
		q := o.Queue(codexChat, orcart.SteerInject)
		q.Run()
		q.Type("a", "A")
		q.Type("b", "B")
		r := runBridge(t, o, 20*time.Millisecond)
		r.shows(t, codexChat, "A", "B")

		// Someone queues C at the end; refresh pushes [A, B, C] while the app still shows [A, B].
		q.Type("c", "C")
		r.shows(t, codexChat, "A", "B", "C")

		// App withdraws "A" (keep: [1]) from the old [A, B] row without expected_queue: must NOT delete C.
		if _, refused := r.ask(t, "session.queue.edit", map[string]any{"session_id": codexChat, "keep": []int{1}}); refused != "queue_changed/orca_queue_changed" {
			t.Fatalf("stale edit after append answers %q, want queue_changed/orca_queue_changed", refused)
		}
		if got := q.Waiting(); !slices.Equal(got, []string{"A", "B", "C"}) {
			t.Fatalf("stale edit after append touched the queue: %v", got)
		}
		// A fresh edit that keeps index 2 (proving it saw the appended tail) works immediately without waiting.
		if answer, refused := r.ask(t, "session.queue.edit", map[string]any{"session_id": codexChat, "keep": []int{2, 1}}); refused != "" || answer != `{"queue":["A","B","C"]}` {
			t.Fatalf("fresh edit keeping appended tail answers %s %q", answer, refused)
		}
		if got := q.Waiting(); !slices.Equal(got, []string{"C", "B"}) {
			t.Fatalf("after fresh edit: %v", got)
		}
	})

	t.Run("a message just queued can be taken back at once", func(t *testing.T) {
		o := orcaisotest.NewChats(t)
		q := o.Queue(codexChat, orcart.SteerInject)
		q.Run()
		q.Type("a", "A")
		q.Type("b", "B")
		r := runBridge(t, o, 20*time.Millisecond)
		r.shows(t, codexChat, "A", "B")
		q.Type("c", "C")
		r.shows(t, codexChat, "A", "B", "C")
		if answer, refused := r.ask(t, "session.queue.edit", map[string]any{"session_id": codexChat, "keep": []int{0, 1}}); refused != "" || answer != `{"queue":["A","B","C"]}` {
			t.Fatalf("taking back the newest message answers %s %q", answer, refused)
		}
		if got := q.Waiting(); !slices.Equal(got, []string{"A", "B"}) {
			t.Fatalf("after the newest was taken back: %v", got)
		}
	})

	t.Run("first row allows immediate edit without expected_queue", func(t *testing.T) {
		o := orcaisotest.NewChats(t)
		q := o.Queue(codexChat, orcart.SteerInject)
		q.Run()
		q.Type("a", "A")
		q.Type("b", "B")
		r := runBridge(t, o, 20*time.Millisecond)
		r.shows(t, codexChat, "A", "B")
		if answer, refused := r.ask(t, "session.queue.edit", map[string]any{"session_id": codexChat, "keep": []int{1}}); refused != "" || answer != `{"queue":["A","B"]}` {
			t.Fatalf("first-row edit answers %s %q", answer, refused)
		}
	})

	t.Run("Orca restart within settle window still refuses stale edit", func(t *testing.T) {
		o := orcaisotest.NewChats(t)
		q := o.Queue(codexChat, orcart.SteerInject)
		q.Run()
		q.Type("a", "A")
		q.Type("b", "B")
		r := runBridge(t, o, 20*time.Millisecond)
		r.shows(t, codexChat, "A", "B")

		o.Fake.Stop()
		waitUntil(t, "chat unlisted while Orca is away", func() bool { return r.row(codexChat).Status == proto.StatusOffline })
		q.Withdraw("a")
		q.Type("c", "C")
		if err := o.Fake.Start(); err != nil {
			t.Fatal(err)
		}
		r.shows(t, codexChat, "B", "C")
		if _, refused := r.ask(t, "session.queue.edit", map[string]any{"session_id": codexChat, "keep": []int{1}}); refused != "queue_changed/orca_queue_changed" {
			t.Fatalf("post-restart stale edit answers %q, want queue_changed/orca_queue_changed", refused)
		}
		if got := q.Waiting(); !slices.Equal(got, []string{"B", "C"}) {
			t.Fatalf("post-restart stale edit touched the queue: %v", got)
		}
	})

	// Regression from TestRapidOrcaChatQueue: a queue empties right before Orca restarts and refills after;
	// the shift timestamp must survive the restart even though shown was empty when Orca went away.
	t.Run("empty before Orca restart preserves settle window", func(t *testing.T) {
		o := orcaisotest.NewChats(t)
		q := o.Queue(codexChat, orcart.SteerInject)
		q.Run()
		q.Type("a", "A")
		r := runBridge(t, o, 20*time.Millisecond)
		r.shows(t, codexChat, "A")

		q.Withdraw("a")
		r.shows(t, codexChat)

		o.Fake.Stop()
		waitUntil(t, "chat unlisted while Orca is away", func() bool { return r.row(codexChat).Status == proto.StatusOffline })
		q.Type("b", "B")
		if err := o.Fake.Start(); err != nil {
			t.Fatal(err)
		}
		r.shows(t, codexChat, "B")
		if _, refused := r.ask(t, "session.queue.edit", map[string]any{"session_id": codexChat, "keep": []int{}}); refused != "queue_changed/orca_queue_changed" {
			t.Fatalf("stale edit after empty+restart answers %q, want queue_changed/orca_queue_changed", refused)
		}
		if got := q.Waiting(); !slices.Equal(got, []string{"B"}) {
			t.Fatalf("stale edit after empty+restart touched the queue: %v", got)
		}
	})
}
