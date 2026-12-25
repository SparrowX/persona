package orcahost

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A chat's waiting messages (#41192, docs/integrations/orca.md "Waiting messages"). A message sent while the chat works
// waits in Orca, which starts the waiting ones in order; the row lists them (Session.queued), those typed in Orca's own
// window too, and the apps change, withdraw or send them with the actions they have for any runtime's queue. Orca does
// not say on the local socket that a queue changed, so the bridge reads it: with the chat's head at each refresh while
// the chat works, right after a change made here, and more often while messages wait behind a turn (queuesMoved).

// orcaQueueSettle is how long an edit without expected_queue is refused after the row's waiting list changed in a way
// that could make an older row's indexes act on another message: 3 seconds covers the bridge-to-node-to-hub push,
// delivery to an app over mobile networks, and an edit already tapped on the row being replaced, while keeping retries
// prompt once the person sees the new list.
const orcaQueueSettle = 3 * time.Second

var (
	// orcaQueuePoll is how often the queues of the working chats that hold messages are read between two refreshes, so a
	// message leaves the row's list as it starts, and is not shown there and in the chat at once.
	orcaQueuePoll = 400 * time.Millisecond
	// orcaQueueRest: the queue of a chat at rest (Orca paused it) is read again at least this often; nothing but a person
	// in Orca moves it.
	orcaQueueRest = 5 * time.Second
	// orcaSteerPoll and orcaSteerPolls bound how long a send waits for Orca to hand a message on to the running turn.
	orcaSteerPoll  = 50 * time.Millisecond
	orcaSteerPolls = 6
)

// orcaQueue is what waits in one chat, as the bridge last read it.
type orcaQueue struct {
	rows      []orcaQueued
	shown     []string  // the ids behind the row's list as it was last made: what the apps' indexes count
	shownOnce bool      // true once queueRow has written at least one row for this chat
	shiftedAt time.Time // when shown last lost, reordered or replaced an id: older indexes may point to another message
	grewAt    time.Time // when a non-empty shown last grew at its end: an older row's keep omits the new tail
	moves     int64     // how many times the list changed: the row's rev moves with it, so the apps read the chat again
	// live: the chat works, by its row or its page, so its queue moves by itself. starts: Orca starts a message, which the
	// chat's row may not say yet. journal: the chat's content is Orca's journal, not Claude's transcript.
	live, starts, journal bool
	rev                   int64     // the chat's last change when its queue was asked for
	readAt                time.Time // when what is kept here was asked for
	changedAt             time.Time // when it was last changed here: what was asked for before does not count
	failedAt              time.Time // when it last could not be read: again after orcaHeadRetry
}

// orcaQueued is one waiting message. taken: Orca took it out for the agent, and the chat does not show it yet.
type orcaQueued struct {
	id, text string
	images   []string
	taken    bool
}

// queueReply is session.queue.send_now's success answer.
type queueReply struct {
	Sent bool `json:"sent"`
}

// queueDue reports whether chat c's queue is to be read with its head at this refresh: while the chat works, the first
// time, after a change made here, once the chat at rest changed (stopped, say, right after a message went into its queue),
// and now and then while messages wait there. Never on an Orca without one.
func (b *Bridge) queueDue(c orcaChat, st *orcart.Status) bool {
	if !st.Has(orcart.CapChatQueue) {
		return false
	}
	live := false
	if c.row != nil {
		status := orcaChatStatus(*c.row)
		live = status == proto.StatusWorking || status == proto.StatusBlocked
	}
	now := b.clock()
	b.mu.Lock()
	defer b.mu.Unlock()
	q := b.queues[c.orca]
	if q == nil {
		q = &orcaQueue{}
		if goneAt := b.queueGone[c.orca]; !goneAt.IsZero() && now.Sub(goneAt) < orcaQueueSettle {
			q.shiftedAt = goneAt
		}
		b.queues[c.orca] = q
	}
	moved := q.rev != c.rev
	q.live, q.journal, q.rev = live, c.agent != "claude", c.rev
	return q.readable(now) && (live || q.starts || moved || !q.readAt.After(q.changedAt) || len(q.rows) > 0 && now.Sub(q.readAt) >= orcaQueueRest)
}

// readable: the queue's last read did not just fail.
func (q *orcaQueue) readable(now time.Time) bool {
	return q.failedAt.IsZero() || now.Sub(q.failedAt) >= orcaHeadRetry
}

// noteQueue keeps what a chat's head (nil: it could not be read), asked for at that time, says waits in it, and reports
// whether the list changed.
// A message leaves the list when the chat shows it, and stays listed until then, as taken. A page of Orca's journal shows
// it once the agent is given it (orcart/held.go). Claude's transcript, a Claude chat's content, does when Claude starts a
// turn with it, but one given to the running turn only once Claude gets to it.
func (b *Bridge) noteQueue(orca string, hd *orcart.Head, asked time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	q := b.queues[orca]
	switch {
	case q == nil: // an Orca whose queues are not read, or a chat not listed yet
		return false
	case hd == nil:
		q.failedAt, q.starts = b.clock(), false
		return false
	}
	q.live, q.starts = q.live || hd.Working, hd.Working && len(hd.Taken) > 0
	var rows []orcaQueued
	for _, r := range q.rows {
		if hd.Held[r.id] || hd.Taken[r.id] && !q.journal {
			r.taken = true
			rows = append(rows, r)
		}
	}
	for _, m := range hd.Queue {
		text, _ := promptText(m, true)
		r := orcaQueued{id: m.ItemID, text: text}
		for _, block := range m.Body.Blocks {
			if block.Path != "" {
				r.images = append(r.images, block.Path)
			}
		}
		rows = append(rows, r)
	}
	same := slices.EqualFunc(q.rows, rows, func(a, b orcaQueued) bool { return a.id == b.id && a.text == b.text })
	q.rows, q.readAt = rows, asked
	if !same {
		q.moves++
	}
	return !same
}

// queueRow puts a chat's waiting messages on its row; an Orca without the methods to change them offers neither the list
// nor its actions, and the chat goes on as before them. Between two turns Orca's row says for a moment that the chat is
// done while the next message is already on its way: the chat goes on working, or the apps would call it finished.
func (b *Bridge) queueRow(row *orcawire.SessionRow, orca string, st *orcart.Status) {
	if !st.Has(orcart.CapChatQueue) {
		row.Capabilities.QueueEdit, row.Capabilities.QueueSendNow = orcawire.CapNotOffered, orcawire.CapNotOffered
		return
	}
	if !st.Has(orcart.CapChatQueueOrder) {
		row.Capabilities.QueueEdit = orcawire.CapNotOffered
	}
	now := b.clock()
	b.mu.Lock()
	defer b.mu.Unlock()
	if q := b.queues[orca]; q != nil {
		if q.starts && (row.Status == proto.StatusDone || row.Status == proto.StatusIdle) {
			row.Status = proto.StatusWorking
		}
		var next []string
		for _, r := range q.rows {
			row.Queued, next = append(row.Queued, r.text), append(next, r.id)
		}
		if q.shownOnce && !slices.Equal(q.shown, next) {
			if len(next) > len(q.shown) && slices.Equal(q.shown, next[:len(q.shown)]) {
				// Pure tail append moves no existing index: an edit that keeps the newest tail index proves it saw
				// this row, while one that omits it could come from a shorter old row and would drop the new tail
				// (but for newestLeaves).
				if len(q.shown) > 0 {
					q.grewAt = now
				}
			} else {
				q.shiftedAt = now
			}
		}
		q.shown, q.shownOnce = next, true
		row.Rev += q.moves
	}
}

// queuesMoved reads the queues of the working chats that hold messages, between two refreshes, and reports whether one
// changed.
func (b *Bridge) queuesMoved(ctx context.Context) bool {
	now := b.clock()
	b.mu.Lock()
	var chats []string
	for orca, q := range b.queues {
		if q.live && len(q.rows) > 0 && q.readable(now) {
			chats = append(chats, orca)
		}
	}
	b.mu.Unlock()
	moved := false
	for _, orca := range chats {
		asked := b.clock()
		hd, _ := b.c.Head(ctx, orca)
		moved = b.noteQueue(orca, hd, asked) || moved
	}
	return moved
}

// queueChanged has the next refresh, which it asks for at once, read a chat's queue again: it was changed here.
func (b *Bridge) queueChanged(orca string) {
	now := b.clock()
	b.mu.Lock()
	if q := b.queues[orca]; q != nil {
		q.changedAt = now
	}
	b.mu.Unlock()
	b.refreshNow()
}

// refreshNow has the bridge read everything again at once.
func (b *Bridge) refreshNow() {
	select {
	case b.wake <- struct{}{}:
	default: // one is asked for already
	}
}

// send is session.send in an open chat, and reports whether the message waits there: behind the turn that runs, unless
// steer asks for it now. Then it goes into the turn where the chat's agent takes one there; else the turn is stopped and
// the message starts the next, as the apps say of Steer.
func (b *Bridge) send(ctx context.Context, orca, key, text string, images []string, steer bool) (bool, error) {
	b.mu.Lock()
	before, again := b.sends[key]
	b.mu.Unlock()
	switch {
	case key != "" && again: // the same operation again: Orca takes one payload for it
		steer = before.steer
	case steer:
		var err error
		if steer, err = b.intoTurn(ctx, orca); err != nil {
			return false, err
		}
	}
	w := b.write(orca, key)
	if key != "" {
		b.mu.Lock()
		b.sends[key] = orcaSend{at: b.sends[key].at, steer: steer}
		b.mu.Unlock()
	}
	queued, err := b.c.SendChat(ctx, w, text, images, steer)
	if err != nil {
		return false, err
	}
	// Orca files a message for the running turn in the queue first, and hands it on at once if the agent can take it.
	for i := 0; queued && steer; i++ {
		if hd, err := b.c.Head(ctx, orca); err == nil && !slices.ContainsFunc(hd.Queue, func(m orcart.JournalItem) bool { return m.ItemID == w.OperationID }) {
			queued = false
		} else if i == orcaSteerPolls || !orcaPause(ctx, orcaSteerPoll) {
			break
		}
	}
	if queued {
		b.queueChanged(orca)
	}
	return queued, nil
}

// intoTurn readies a chat for a message that should not wait for the running turn: true when the agent takes one into
// the turn; else it stops the turn, unless that waits on the user, whose answer comes first, or a waiting message is
// about to start (onItsWay). A chat that cannot be read is left to Orca (true), which puts a message for the turn there or
// in the queue.
func (b *Bridge) intoTurn(ctx context.Context, orca string) (bool, error) {
	hd, err := b.c.Head(ctx, orca)
	if err != nil || !hd.Working || len(hd.Prompts) > 0 {
		return err != nil, nil
	}
	// Read now: a chat may learn what its agent takes only once that runs. An Orca before 1.4.290 does not say.
	if o, err := b.c.Options(ctx, orca); err != nil || o.Steering == orcart.SteerInject {
		return true, nil
	}
	if onItsWay(hd) {
		return false, nil
	}
	return false, b.c.CancelSession(ctx, b.write(orca, ""))
}

// onItsWay reports whether Orca took a message up that the agent has not begun with. A stop would keep it from the agent:
// one that waited goes back in the queue, and one that did not is never given to the agent at all.
func onItsWay(hd *orcart.Head) bool {
	for _, held := range hd.Taken {
		if held {
			return true
		}
	}
	return false
}

// newestLeaves: an edit takes back the newest of the waiting messages and nothing else, as after a slip. It saw that
// message: on a row from before it the same indexes are the whole list, an edit that changes nothing, and no app sends one.
func newestLeaves(keep []int, waiting int) bool {
	for i, k := range keep {
		if k != i {
			return false
		}
	}
	return len(keep) == waiting-1
}

// editQueue is session.queue.edit: keep are the indexes of the waiting messages that stay, in the order they should have;
// the others leave. It answers the queue as it was, with its pictures, so the app can put a message back in its box.
// Nothing changes when the queue is not the one the row showed, or expected (what the app shows, when it says so). The
// messages change places before any leaves: when the queue moves on meanwhile, none is gone that the app did not get. For
// the same reason the edit has worked once one has left, also when the agent was faster with another.
func (b *Bridge) editQueue(ctx context.Context, orca string, keep []int, expected []string) (any, error) {
	if st := b.status(ctx); !st.Has(orcart.CapChatQueue) || !st.Has(orcart.CapChatQueueOrder) {
		return nil, orcaQueueErr("queue_edit_unsupported", "queue_edit_unsupported")
	}
	asked := b.clock()
	hd, err := b.c.Head(ctx, orca)
	if err != nil {
		return nil, orcaWriteErr(err)
	}
	b.noteQueue(orca, hd, asked)
	defer b.queueChanged(orca)
	var rows []orcaQueued
	var shown []string
	var shiftedAt, grewAt time.Time
	b.mu.Lock()
	if q := b.queues[orca]; q != nil {
		rows, shown, shiftedAt, grewAt = q.rows, q.shown, q.shiftedAt, q.grewAt
	}
	b.mu.Unlock()
	if len(rows) == 0 {
		return nil, orcaQueueErr("nothing_queued", "nothing_queued")
	}
	was := proto.QueueEdit{}
	stays := make([]bool, len(rows))
	changed := keep == nil || !slices.EqualFunc(rows, shown, func(r orcaQueued, id string) bool { return r.id == id })
	for i, r := range rows {
		was.Queue = append(was.Queue, r.text)
		changed = changed || expected != nil && (len(expected) != len(rows) || strings.TrimSpace(expected[i]) != strings.TrimSpace(r.text))
	}
	for _, i := range keep {
		if i < 0 || i >= len(rows) || stays[i] {
			changed = true
			break
		}
		stays[i] = true
	}
	if !changed && expected == nil {
		now := b.clock()
		if !shiftedAt.IsZero() && now.Sub(shiftedAt) < orcaQueueSettle {
			changed = true
		} else if !grewAt.IsZero() && now.Sub(grewAt) < orcaQueueSettle && !stays[len(rows)-1] && !newestLeaves(keep, len(rows)) {
			changed = true
		}
	}
	if changed {
		return nil, orcaQueueErr("queue_changed", "orca_queue_changed")
	}
	var now, want []string // the waiting messages that stay, in the order they have and in the one they should have
	for i, r := range rows {
		switch {
		case r.taken && !stays[i]:
			return nil, orcaQueueErr("queue_taken", "orca_queue_taken")
		case stays[i] && !r.taken:
			now = append(now, r.id)
		}
		if pictures := b.local.Pictures(r.images); len(pictures) > 0 {
			if was.Images == nil {
				was.Images = make([][]proto.Image, len(rows))
			}
			was.Images[i] = pictures
		}
	}
	for _, i := range keep {
		if !rows[i].taken {
			want = append(want, rows[i].id)
		}
	}
	for _, move := range orcaQueueMoves(now, want) {
		if moved, err := b.c.MoveQueued(ctx, b.write(orca, ""), move.id, move.before); err != nil {
			return nil, orcaWriteErr(err)
		} else if !moved {
			return nil, orcaQueueErr("queue_changed", "orca_queue_changed")
		}
	}
	out := false
	for i, r := range rows {
		if stays[i] {
			continue
		}
		left, err := b.takeOut(ctx, orca, r.id)
		switch {
		case left:
			out = true
		case out:
		case err != nil:
			return nil, orcaWriteErr(err)
		default:
			return nil, orcaQueueErr("queue_taken", "orca_queue_taken")
		}
	}
	return was, nil
}

// takeOut takes the waiting message id out of the queue; false: the agent has it. When Orca's answer got lost it asks once
// more, as the same operation, which Orca does once: else the message could be gone and nobody told.
func (b *Bridge) takeOut(ctx context.Context, orca, id string) (bool, error) {
	w := b.write(orca, "")
	left, err := b.c.DropQueued(ctx, w, id)
	if answerLost(err) {
		left, err = b.c.DropQueued(ctx, w, id)
	}
	return left, err
}

// orcaQueueMove puts the waiting message id right before another ("": at the end).
type orcaQueueMove struct{ id, before string }

// orcaQueueMoves are the moves, to make in order, that turn the order now into want (the same ids), as few as it takes:
// a longest run of messages already in order stays where it is.
func orcaQueueMoves(now, want []string) []orcaQueueMove {
	run, prev, last := make([]int, len(want)), make([]int, len(want)), -1
	for i, id := range want {
		run[i], prev[i] = 1, -1
		for j := range i {
			if slices.Index(now, want[j]) < slices.Index(now, id) && run[j]+1 > run[i] {
				run[i], prev[i] = run[j]+1, j
			}
		}
		if last < 0 || run[i] > run[last] {
			last = i
		}
	}
	stays := make([]bool, len(want))
	for ; last >= 0; last = prev[last] {
		stays[last] = true
	}
	var moves []orcaQueueMove
	before := ""
	for i := len(want) - 1; i >= 0; i-- { // from the end: the one a message goes before is in place
		if !stays[i] {
			moves = append(moves, orcaQueueMove{want[i], before})
		}
		before = want[i]
	}
	return moves
}

// sendQueuedNow is session.queue.send_now: the first waiting message goes to the agent now and the rest follow in order,
// as the apps say of it; a queue Orca had paused goes on so. Unless the chat's agent takes a message into its turn, that
// is stopped first, or Orca would hold the message until the turn ends; not while the message before it is on its way
// (onItsWay), which pressing twice asks for. Orca can also send the whole queue as one message (queuedMessagesSendAll);
// that rewrites the words, and the apps could not tell their own messages in it.
func (b *Bridge) sendQueuedNow(ctx context.Context, orca string) (any, error) {
	if !b.status(ctx).Has(orcart.CapChatQueue) {
		return nil, orcaQueueErr("send_now_unsupported", "send_now_unsupported")
	}
	defer b.queueChanged(orca)
	hd, err := b.c.Head(ctx, orca)
	if err != nil {
		return nil, orcaWriteErr(err)
	}
	switch {
	case len(hd.Queue) == 0 && len(hd.Taken) == 0:
		return nil, orcaQueueErr("nothing_queued", "nothing_queued")
	case len(hd.Queue) == 0: // the last one went already
		return queueReply{Sent: true}, nil
	}
	if hd.Working && len(hd.Prompts) == 0 && !onItsWay(hd) {
		if o, err := b.c.Options(ctx, orca); err == nil && o.Steering != orcart.SteerInject {
			if err := b.c.CancelSession(ctx, b.write(orca, "")); err != nil {
				return nil, orcaWriteErr(err)
			}
		}
	}
	if err := b.c.SendQueued(ctx, b.write(orca, ""), hd.Queue[0].ItemID); err != nil {
		return nil, orcaWriteErr(err)
	}
	return queueReply{Sent: true}, nil
}

// orcaQueueErr is a refusal of a queue action, nothing done: its code, and the reason whose words the hub shows
// (rpc-errors.<reason>).
func orcaQueueErr(code, reason string) *rpc.Error {
	return orcaChatErr(code, reason, &chatErrorData{Delivered: "none"}, "")
}

// orcaPause waits for d; false when ctx ended first.
func orcaPause(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
