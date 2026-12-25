package agy

import (
	"context"
	"slices"
	"sync"
	"time"
)

// defaultQueuePollEvery is how often a busy agy pane's screen is read in the
// background for queued lines when no per-book interval override is set.
const defaultQueuePollEvery = 2 * time.Second

// QueueWatch reports whether a previously recorded prompt has been consumed in
// the transcript (or lost to a transcript rewind/replacement). QueueBook
// serializes all calls on a single QueueWatch behind the item's own mutex,
// outside the book lock.
type QueueWatch interface {
	Consumed() bool
}

// QueueHost supplies the host capabilities QueueBook needs from the node:
// reading queued preview lines from a busy terminal pane, lazily opening a
// transcript consumption watch, and notifying session listeners after a
// background screen poll changes the projected queue.
type QueueHost interface {
	ReadQueuedLines(ctx context.Context, pane string) ([]string, error)
	OpenWatch(id, pane, text string, at time.Time) QueueWatch
	Notify()
}

type queuedItem struct {
	mu    sync.Mutex // serializes lazy watch creation and watch.Consumed() outside QueueBook.mu
	text  string
	watch QueueWatch
	at    time.Time
}

type paneQueue struct {
	session      string
	conversation string
	tracked      []*queuedItem
	screenQueued []string
	screenAt     time.Time
	screenGen    uint64
	reading      bool
	repoll       bool
}

func (p *paneQueue) matchesConversation(conversation string) bool {
	if p == nil {
		return false
	}
	return conversation == "" || p.conversation == "" || p.conversation == conversation
}

func (p *paneQueue) nonEmpty() bool {
	return len(p.tracked) > 0 || len(p.screenQueued) > 0
}

func (p *paneQueue) combine() []string {
	return combineItems(p.tracked, p.screenQueued, func(i *queuedItem) string { return i.text })
}

// QueueBook owns the per-pane queued follow-up prompts, screen preview
// snapshots, generation fencing, and background screen polling state for busy
// Antigravity panes. Its zero value is ready for use.
type QueueBook struct {
	mu          sync.Mutex
	byPane      map[string]*paneQueue
	nowFn       func() time.Time
	pollEvery   time.Duration
	activePolls int
	idle        chan struct{}
}

// SetPollEvery overrides the background screen poll interval for this book.
// Non-positive durations restore defaultQueuePollEvery.
func (q *QueueBook) SetPollEvery(d time.Duration) {
	q.mu.Lock()
	q.pollEvery = d
	q.mu.Unlock()
}

// SetClock overrides the clock used for item timestamps and poll intervals.
// A nil function restores time.Now.
func (q *QueueBook) SetClock(now func() time.Time) {
	q.mu.Lock()
	q.nowFn = now
	q.mu.Unlock()
}

func (q *QueueBook) nowLocked() time.Time {
	if q.nowFn != nil {
		return q.nowFn()
	}
	return time.Now()
}

func (q *QueueBook) pollEveryLocked() time.Duration {
	if q.pollEvery > 0 {
		return q.pollEvery
	}
	return defaultQueuePollEvery
}

func (q *QueueBook) paneLocked(pane, id, conversation string) *paneQueue {
	if q.byPane == nil {
		q.byPane = map[string]*paneQueue{}
	}
	p := q.byPane[pane]
	if p == nil || !p.matchesConversation(conversation) {
		p = &paneQueue{session: id, conversation: conversation}
		q.byPane[pane] = p
		return p
	}
	p.session = id
	if conversation != "" {
		p.conversation = conversation
	}
	return p
}

// Record appends a prompt accepted into agy's TUI queue while busy and
// optionally replaces the pane's screen preview snapshot.
func (q *QueueBook) Record(pane, id, conversation, text string, watch QueueWatch, screenLines []string) {
	if pane == "" {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	now := q.nowLocked()
	p := q.paneLocked(pane, id, conversation)
	p.tracked = append(p.tracked, &queuedItem{
		text:  text,
		watch: watch,
		at:    now,
	})
	if screenLines != nil {
		p.screenQueued = slices.Clone(screenLines)
		p.screenAt = now
		p.screenGen++
		p.repoll = false
	}
}

// ItemsFor returns the currently queued messages for a busy pane, pruning
// tracked prompts already consumed in the transcript and scheduling a
// background screen poll without blocking the session list.
func (q *QueueBook) ItemsFor(host QueueHost, pane, id, conversation string) []string {
	if pane == "" {
		return nil
	}
	q.mu.Lock()
	p := q.paneLocked(pane, id, conversation)
	trackedSnap := slices.Clone(p.tracked)
	q.mu.Unlock()

	// Check transcript consumption outside q.mu because watch.Consumed reads the transcript file.
	var consumed []*queuedItem
	for _, item := range trackedSnap {
		item.mu.Lock()
		if item.watch == nil && host != nil {
			item.watch = host.OpenWatch(id, pane, item.text, item.at)
		}
		done := item.watch != nil && item.watch.Consumed()
		item.mu.Unlock()
		if done {
			consumed = append(consumed, item)
		}
	}

	q.mu.Lock()
	defer q.mu.Unlock()
	cur := q.byPane[pane]
	if cur != p {
		if cur != nil && cur.matchesConversation(conversation) {
			return cur.combine()
		}
		return nil
	}
	needPollNow := false
	if len(consumed) > 0 {
		consumedSet := make(map[*queuedItem]bool, len(consumed))
		for _, item := range consumed {
			consumedSet[item] = true
		}
		kept := p.tracked[:0]
		var removed []*queuedItem
		for _, item := range p.tracked {
			if consumedSet[item] {
				removed = append(removed, item)
			} else {
				kept = append(kept, item)
			}
		}
		clear(p.tracked[len(kept):])
		p.tracked = kept
		if len(removed) > 0 {
			// Drop matching stale screen previews immediately so a consumed prompt does not flash back before the next poll.
			if len(p.screenQueued) > 0 {
				for _, item := range removed {
					for i, preview := range p.screenQueued {
						if PreviewMatchesText(preview, item.text) {
							p.screenQueued = slices.Delete(p.screenQueued, i, i+1)
							break
						}
					}
				}
			}
			p.screenGen++
			needPollNow = true
		}
	}

	if host != nil {
		if needPollNow && p.reading {
			p.repoll = true
		}
		now := q.nowLocked()
		if !p.reading && (needPollNow || p.screenAt.IsZero() || now.Sub(p.screenAt) >= q.pollEveryLocked()) {
			p.reading = true
			p.repoll = false
			p.screenAt = now
			gen := p.screenGen
			if q.activePolls == 0 {
				q.idle = make(chan struct{})
			}
			q.activePolls++
			go q.poll(host, pane, p, gen)
		}
	}
	return p.combine()
}

func (q *QueueBook) poll(host QueueHost, pane string, p *paneQueue, gen uint64) {
	defer func() {
		q.mu.Lock()
		q.activePolls--
		if q.activePolls == 0 && q.idle != nil {
			close(q.idle)
			q.idle = nil
		}
		q.mu.Unlock()
	}()
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		lines, err := host.ReadQueuedLines(ctx, pane)
		cancel()

		q.mu.Lock()
		var changed, repoll bool
		if q.byPane[pane] == p {
			if err == nil && p.screenGen == gen {
				before := p.combine()
				p.screenQueued = slices.Clone(lines)
				after := p.combine()
				changed = !slices.Equal(before, after)
			}
			if p.repoll {
				p.repoll = false
				p.screenAt = q.nowLocked()
				gen = p.screenGen
				repoll = true
			} else {
				p.reading = false
			}
		}
		q.mu.Unlock()

		if changed {
			host.Notify()
		}
		if !repoll {
			return
		}
	}
}

// Has reports whether pane (or any pane for id) currently tracks queued
// messages for conversation.
func (q *QueueBook) Has(id, pane, conversation string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if pane != "" {
		if p := q.byPane[pane]; p != nil && (id == "" || p.session == "" || p.session == id) && p.matchesConversation(conversation) && p.nonEmpty() {
			return true
		}
	}
	if id != "" {
		for _, p := range q.byPane {
			if p.session == id && p.matchesConversation(conversation) && p.nonEmpty() {
				return true
			}
		}
	}
	return false
}

// Clear drops the pane entry and every entry whose session equals id.
func (q *QueueBook) Clear(id, pane string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if pane != "" {
		delete(q.byPane, pane)
	}
	if id != "" {
		for key, p := range q.byPane {
			if p.session == id {
				delete(q.byPane, key)
			}
		}
	}
}

// Forget removes panes that are not live and are not currently being read by a
// background poll.
func (q *QueueBook) Forget(live map[string]bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for pane, p := range q.byPane {
		if !live[pane] && !p.reading {
			delete(q.byPane, pane)
		}
	}
}

// isPolling reports whether pane currently has a background screen poll in flight.
func (q *QueueBook) isPolling(pane string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	p := q.byPane[pane]
	return p != nil && p.reading
}

// WaitIdle waits until all in-flight background screen polls (including polls
// superseded by Clear or a conversation switch) have exited, or ctx is done.
func (q *QueueBook) WaitIdle(ctx context.Context) error {
	for {
		q.mu.Lock()
		ch := q.idle
		q.mu.Unlock()
		if ch == nil {
			return nil
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
