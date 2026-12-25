package orcahost

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// An open chat (#41424, docs/integrations/orca.md "An open chat"). While somebody has a chat open whose content is Orca's
// journal, the node watches it here (session.watch), and what happens in it goes to the apps as it happens
// (session.items), each push going on from the one before. Orca tells nothing by itself on the local socket, so the
// bridge looks at the journal's end: often while the chat moves, now and then at rest, at once when it was written to from
// here or its row changed, and never for a chat nobody has open. What is new since an event is session.items' to say
// (chatJournal.since), for a push as for an app that asks, so an open chat shows what opening it again shows.

const (
	// followMoving is the pause between two looks at a chat in which something happened within followLull, or that was
	// just written to from here; followWorking at one that works and says nothing (a long command); followRest at one
	// at rest; followAsleep at one in which nothing can happen before its row says so: closed, or not listed.
	followMoving  = 400 * time.Millisecond
	followWorking = time.Second
	followRest    = 5 * time.Second
	followAsleep  = time.Hour
	followLull    = 10 * time.Second
	// followAgain is the pause after a look that failed; twice as long after each more, followRest at the most.
	followAgain = 500 * time.Millisecond
	// followPages is how much of what they missed the apps are sent, in pages; they ask for the rest.
	followPages = 8
	// followFails is how many looks fail in a row before the log says so.
	followFails = 5
)

// orcaWatchParams are session.watch's params: the apps have the chat up to the event since_seq of that history (0: the
// hub knows nothing of it yet). transcript: its content is a transcript the node reads, and so the node's to follow.
type orcaWatchParams struct {
	SinceSeq   int    `json:"since_seq"`
	History    string `json:"history"`
	Transcript bool   `json:"transcript"`
}

// itemsPush is session.items as the bridge sends it: a page of what is new. batch_more: another one follows at once.
type itemsPush struct {
	SessionID string `json:"session_id"`
	itemsPage
	BatchMore bool `json:"batch_more,omitempty"`
}

// openChat is a chat somebody has open.
type openChat struct {
	persona string
	stop    context.CancelFunc
	nudged  chan struct{} // look now
	wrote   atomic.Bool   // it was written to from here since the last look
	row     openRow       // its row at the last refresh; Bridge.mu guards it

	mu sync.Mutex // one look at a time; it guards the rest
	// What the apps have of the chat is all of it up to an event of a history.
	history string // "": nobody knows
	at      int64
	late    bool                  // its end could not be read when it was opened
	back    bool                  // the hub or the node was away: the apps are told what they missed
	told    map[string]proto.Item // the items pushed, by id, as they went out last
	moved   time.Time             // when something last happened in it, or was asked of it from here
	closed  bool                  // in Orca, at the last look
	fails   int                   // the looks in a row that failed
}

// openRow is what of a chat's row says that something happened in it.
type openRow struct {
	rev    int64
	status string
}

// watch is session.watch: somebody has the chat open from now on.
func (b *Bridge) watch(ctx context.Context, persona string, p orcaWatchParams) {
	life, stop := context.WithCancel(rpc.ConnContext(ctx))
	go b.follow(life, b.opened(ctx, persona, p, stop))
}

// opened is a chat somebody opens, in place of what was open of it before (stop ends its follower). The place its pushes
// go on from is settled now, before the node gets its answer: an app asks for what is before that place right after.
func (b *Bridge) opened(ctx context.Context, persona string, p orcaWatchParams, stop context.CancelFunc) *openChat {
	o := &openChat{persona: persona, stop: stop, nudged: make(chan struct{}, 1), history: p.History, at: int64(max(p.SinceSeq, 0))}
	_, o.closed = b.chatOf(persona)
	b.mu.Lock()
	if b.left[persona] {
		o.at = 0 // whoever opens it now reads it: the hub's place is that of apps that have left
		delete(b.left, persona)
	}
	b.mu.Unlock()
	if o.back = o.at > 0; !o.back {
		o.late = !b.fromTheEnd(ctx, o)
	}
	b.mu.Lock()
	if b.open == nil {
		b.open = map[string]*openChat{}
	}
	old := b.open[persona]
	b.open[persona] = o
	b.mu.Unlock()
	if old != nil {
		old.stop()
	}
	return o
}

// fromTheEnd has a chat's pushes go on from the journal's end as it is now; false when it cannot be read.
func (b *Bridge) fromTheEnd(ctx context.Context, o *openChat) bool {
	orca, _ := b.chatOf(o.persona)
	if orca == "" {
		return false
	}
	hd, err := b.c.Head(ctx, orca)
	if err != nil {
		return false
	}
	if j := (&chatJournal{epoch: hd.Epoch}); o.history == "" || o.history == j.history() {
		o.history, o.at = j.history(), hd.Live
	}
	return true
}

// unwatch is session.unwatch: nobody has the chat open any more.
func (b *Bridge) unwatch(persona string) {
	b.mu.Lock()
	if b.left == nil {
		b.left = map[string]bool{}
	}
	b.left[persona] = true
	o := b.open[persona]
	b.mu.Unlock()
	if o != nil {
		b.ends(o)
	}
}

// ends stops following an open chat; another watch of the same chat that took its place goes on.
func (b *Bridge) ends(o *openChat) {
	b.mu.Lock()
	if b.open[o.persona] == o {
		delete(b.open, o.persona)
	}
	b.mu.Unlock()
	o.stop()
}

// upToDate looks at an open chat before an app that opens it, too, reads its newest page. What the page has in a fold would
// be pushed after it otherwise, and an app that gets a step of a fold it has gives up the fold with all its other steps.
func (b *Bridge) upToDate(ctx context.Context, persona string) {
	b.mu.Lock()
	o := b.open[persona]
	b.mu.Unlock()
	if o != nil {
		b.look(ctx, o, b.now())
	}
}

// chatOf is Orca's session id of a chat the bridge lists, one Persona has just started among them ("" for any other),
// and whether it is closed.
func (b *Bridge) chatOf(persona string) (orca string, closed bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.chatOfLocked(persona), b.closed[persona]
}

func (b *Bridge) chatOfLocked(persona string) string {
	if orca := b.orcaOf[persona]; orca != "" {
		return orca
	}
	for started, s := range b.starts {
		if string(s.row.SessionID) == persona {
			return started
		}
	}
	return ""
}

// wroteTo has a chat looked at now where it is open, and often for a while: something was written to it from here.
func (b *Bridge) wroteTo(orca string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for persona, o := range b.open {
		if b.chatOfLocked(persona) == orca {
			o.wrote.Store(true)
			o.lookNow()
		}
	}
}

// noteRows has the open chats whose rows changed looked at now: a turn began or ended on the computer, a chat was closed or
// is back.
func (b *Bridge) noteRows(rows []*orcawire.SessionRow) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, row := range rows {
		o, now := b.open[string(row.SessionID)], openRow{row.Rev, row.Status}
		if o != nil && o.row != now {
			o.row = now
			o.lookNow()
		}
	}
}

func (o *openChat) lookNow() {
	select {
	case o.nudged <- struct{}{}:
	default: // asked for already
	}
}

// follow looks at an open chat until ctx ends. The node does not say so when its hub is gone, and nobody watches then
// either: a hub that comes back asks again for the chats it wants.
func (b *Bridge) follow(ctx context.Context, o *openChat) {
	defer b.ends(o)
	for pause := time.Duration(0); ; {
		t := time.NewTimer(pause)
		select {
		case <-ctx.Done():
		case <-t.C:
		case <-o.nudged:
		}
		t.Stop()
		if ctx.Err() != nil || !b.local.Watched(o.persona) {
			return
		}
		pause = b.look(ctx, o, b.now())
	}
}

// look brings the apps up to where a chat is now, and is how long to wait before the next look.
func (b *Bridge) look(ctx context.Context, o *openChat, now time.Time) time.Duration {
	o.mu.Lock()
	defer o.mu.Unlock()
	orca, closed := b.chatOf(o.persona)
	if o.wrote.Swap(false) || closed && !o.closed { // Orca may write a chat's last rows after it was closed
		o.moved = now
	}
	if o.closed = closed; orca == "" {
		return followAsleep
	}
	asked := b.clock()
	hd, err := b.c.Head(ctx, orca)
	if err == nil {
		if b.noteQueue(orca, hd, asked) { // a waiting message the chat shows from here on leaves its row's list with it
			b.refreshNow()
		}
		var moved bool
		if moved, err = b.bring(ctx, o, &chatJournal{c: b.c, orca: orca, epoch: hd.Epoch, live: hd.Live}); moved {
			o.moved = now
		}
	}
	lull := now.Sub(o.moved) >= followLull
	switch {
	case closed && lull:
		return followAsleep
	case err != nil:
		if o.fails++; o.fails == followFails && ctx.Err() == nil && !errors.Is(err, orcart.ErrNotRunning) {
			b.logf("orca bridge: following %s: %v", orca, err)
		}
		return min(followAgain<<min(o.fails-1, 8), followRest)
	}
	o.fails = 0
	switch {
	case !lull:
		return followMoving
	case hd.Working && len(hd.Prompts) == 0: // else it waits for a person
		return followWorking
	}
	return followRest
}

// bring tells the apps what happened in a chat since they last heard of it, up to the end j has read; false: nothing did.
func (b *Bridge) bring(ctx context.Context, o *openChat, j *chatJournal) (bool, error) {
	if o.history == "" && o.at <= j.live {
		o.history = j.history()
	}
	if o.history != j.history() { // rewound or cleared: every app reads the chat anew
		o.history, o.at, o.late, o.back, o.told = j.history(), j.live, false, false, nil
		at := int(o.at)
		page := j.answer([]proto.Item{}, o.at)
		page.FromSeq, page.CommittedToSeq = &at, &at
		return true, b.push(o, page, false)
	}
	if o.late && j.live > afterItems {
		// No app has anything of a chat that could not be read when it was opened. A short one comes whole, as a new one
		// does; a long one an app opens at its end, and asks for that itself.
		o.at = j.live
	}
	o.late = false
	if j.live <= o.at {
		o.back = false // they missed nothing
		return false, nil
	}
	for n := range followPages {
		at := int(o.at)
		j.whole = o.back
		page, err := j.page(ctx, orcaItemsParams{AfterSeq: &at})
		if err != nil {
			return n > 0, err
		}
		o.back = false
		more := page.MoreAfter
		page.MoreAfter = more && n == followPages-1
		if news := o.news(page.Items); !j.whole {
			page.Items = news
		}
		if err := b.push(o, page, more); err != nil {
			return n > 0, err
		}
		if o.at = int64(page.ToSeq); !more {
			return true, nil
		}
	}
	o.at, o.told = j.live, nil
	return true, nil
}

func (b *Bridge) push(o *openChat, page *itemsPage, more bool) error {
	return b.peer.Notify("session.items", itemsPush{SessionID: o.persona, itemsPage: *page, BatchMore: more})
}

// news are the items of a page the apps were not sent yet, or not as they are now. Orca writes rows again without a change:
// the user's when the agent takes the message, a reply once something follows it, the replies of earlier turns at a stop. A
// page without news still goes out, so that the apps know they have the chat up to there and do not ask for it. A whole one
// goes out as it is: a fold an app has gives way to all of its steps, or it keeps none.
func (o *openChat) news(items []proto.Item) []proto.Item {
	out := []proto.Item{}
	if o.told == nil {
		o.told = map[string]proto.Item{}
	}
	for _, it := range items {
		if sent, ok := o.told[it.ID]; !ok || !reflect.DeepEqual(sent, it) {
			out = append(out, it)
		}
		o.told[it.ID] = it
	}
	if len(o.told) > 2*backItems { // no page brings again what is that far back
		places := make([]int, 0, len(o.told))
		for _, it := range o.told {
			places = append(places, it.Seq)
		}
		slices.Sort(places)
		first := places[len(places)-backItems]
		maps.DeleteFunc(o.told, func(_ string, it proto.Item) bool { return it.Seq < first })
	}
	return out
}
