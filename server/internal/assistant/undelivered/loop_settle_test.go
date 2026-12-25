package undelivered

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// compactionRefusal is the node's busy refusal while its process still carries the compaction flag.
func compactionRefusal() error {
	return &rpc.Error{Code: assistantwire.CodeConversationBusy, Message: "compacting",
		Data: json.RawMessage(`{"reason":"compacting"}`)}
}

func seenCompaction(state string) assistantwire.DeviceSessions {
	return assistantwire.DeviceSessions{MachineID: "server", Sessions: []proto.Session{{
		SessionID: "conv1", Status: proto.StatusIdle, Compaction: &proto.Compaction{State: state},
	}}}
}

// waitFor polls condition on a timer channel without time.Sleep (the sleep ratchet starts a new test file at zero).
func waitFor(t *testing.T, timeout time.Duration, what string, ok func() bool) {
	t.Helper()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		if ok() {
			return
		}
		select {
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s", what)
		case <-tick.C:
		}
	}
}

// Run the real Loop with a very long poll tick and a short settle interval: the short retry must be woken by its
// own deadline, not by the 15s/global tick (the reviewer's finding #1).
func TestLoopWakesOnShortSettleDeadline(t *testing.T) {
	oldTick, oldSettle := undeliveredTick, undeliveredCompactionSettleWait
	undeliveredTick = time.Hour
	undeliveredCompactionSettleWait = 100 * time.Millisecond
	t.Cleanup(func() { undeliveredTick, undeliveredCompactionSettleWait = oldTick, oldSettle })

	c, h := newBook(t)
	var mu sync.Mutex
	tries := 0
	h.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		if method != assistantwire.DeviceSessionSend {
			return nil, nil
		}
		mu.Lock()
		defer mu.Unlock()
		tries++
		if tries == 1 {
			return nil, compactionRefusal()
		}
		return nil, nil
	})

	// The compaction ended before the message was kept; the list state is cached even with an empty queue.
	c.Seen(seenCompaction(proto.CompactionDone))
	if _, err := c.KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{
		MachineID: "server", SessionID: "conv1",
		Params: map[string]any{"text": "after compact", "client_msg_id": "msg-loop"},
		Human:  true, Lang: "en", Code: assistantwire.CodeConversationBusy, Reason: assistantwire.BusyReasonCompacting,
	}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		c.Loop(ctx)
		close(done)
	}()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("Loop did not stop after ctx cancellation")
		}
	}()

	waitFor(t, 3*time.Second, "the short-deadline retry to deliver", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return tries >= 2
	})
	mu.Lock()
	n := tries
	mu.Unlock()
	if n != 2 {
		t.Fatalf("send tries = %d, want the short-deadline retry to deliver without waiting for the long tick", n)
	}
	if c.HasKept(context.Background(), "conv1", "msg-loop") {
		t.Fatal("message still kept after delivery")
	}
}

// When the list already reports compaction ended before the first keep (the node flag lags the boundary), the first
// keep itself must enter the short settle window instead of the 60s fallback (reviewer's finding #2).
func TestFirstKeepAfterCompactionEndedUsesSettleWindow(t *testing.T) {
	oldSettle := undeliveredCompactionSettleWait
	undeliveredCompactionSettleWait = 5 * time.Second
	t.Cleanup(func() { undeliveredCompactionSettleWait = oldSettle })

	c, _ := newBook(t)
	c.Seen(seenCompaction(proto.CompactionDone))
	kept, err := c.KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{
		MachineID: "server", SessionID: "conv1",
		Params: map[string]any{"text": "late keep", "client_msg_id": "msg-late"},
		Human:  true, Lang: "en", Code: assistantwire.CodeConversationBusy, Reason: assistantwire.BusyReasonCompacting,
	})
	if err != nil {
		t.Fatal(err)
	}
	if kept.NextAt == nil {
		t.Fatal("missing next_at")
	}
	until := time.Until(*kept.NextAt)
	if until < 4*time.Second || until > 6*time.Second {
		t.Fatalf("first keep NextAt in %v, want ~5s settle window, not the 60s fallback", until)
	}
	q, _ := c.Views(context.Background())
	if q["conv1"][0].CompactionEndedAt.IsZero() {
		t.Fatal("CompactionEndedAt not recorded for a late first keep")
	}
}

// Repeated list changes must not reset the 30s settle window: the window starts at the first ended list and is
// bounded; afterwards a compacting refusal falls back to the low-frequency interval.
func TestSettleWindowIsNotResetByLaterLists(t *testing.T) {
	oldSettle, oldWindow, oldFallback := undeliveredCompactionSettleWait, undeliveredCompactionSettleWindow, undeliveredCompactionFallback
	undeliveredCompactionSettleWait = 100 * time.Millisecond
	undeliveredCompactionSettleWindow = 300 * time.Millisecond
	undeliveredCompactionFallback = time.Second
	t.Cleanup(func() {
		undeliveredCompactionSettleWait, undeliveredCompactionSettleWindow, undeliveredCompactionFallback = oldSettle, oldWindow, oldFallback
	})

	c, h := newBook(t)
	h.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		if method != assistantwire.DeviceSessionSend {
			return nil, nil
		}
		return nil, compactionRefusal()
	})
	if _, err := c.KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{
		MachineID: "server", SessionID: "conv1",
		Params: map[string]any{"text": "during compact", "client_msg_id": "msg-window"},
		Human:  true, Lang: "en", Code: assistantwire.CodeConversationCompacting,
	}); err != nil {
		t.Fatal(err)
	}
	c.Seen(seenCompaction(proto.CompactionRunning))
	c.Seen(seenCompaction(proto.CompactionDone))
	q, _ := c.Views(context.Background())
	endedAt := q["conv1"][0].CompactionEndedAt
	if endedAt.IsZero() {
		t.Fatal("CompactionEndedAt not set")
	}
	// A list change with unrelated background state must not move the window start.
	list := seenCompaction(proto.CompactionDone)
	list.Sessions[0].BackgroundWorking = true
	c.Seen(list)
	q, _ = c.Views(context.Background())
	if !q["conv1"][0].CompactionEndedAt.Equal(endedAt) {
		t.Fatalf("CompactionEndedAt reset to %v, want %v", q["conv1"][0].CompactionEndedAt, endedAt)
	}

	// The refusal after the window is older than the bound: NextAt uses the fallback, not the settle interval.
	b := &c.undelivered
	b.mu.Lock()
	b.st["conv1"][0].CompactionEndedAt = endedAt.Add(-time.Hour)
	b.mu.Unlock()
	c.undeliveredSend(context.Background(), "conv1")
	q, _ = c.Views(context.Background())
	until := time.Until(q["conv1"][0].NextAt)
	if until < 900*time.Millisecond || until > 1100*time.Millisecond {
		t.Fatalf("NextAt in %v after the settle window, want ~1s fallback", until)
	}
}

// While the node keeps refusing with compacting past the 30s settle window, the real loop falls back to the
// low-frequency interval instead of polling on the short settle deadline forever; the window starts once.
func TestLoopFallsBackToLowFrequencyAfterSettleWindow(t *testing.T) {
	oldTick, oldSettle, oldWindow, oldFallback := undeliveredTick, undeliveredCompactionSettleWait, undeliveredCompactionSettleWindow, undeliveredCompactionFallback
	undeliveredTick = time.Hour
	undeliveredCompactionSettleWait = 50 * time.Millisecond
	undeliveredCompactionSettleWindow = 300 * time.Millisecond
	undeliveredCompactionFallback = 500 * time.Millisecond
	t.Cleanup(func() {
		undeliveredTick, undeliveredCompactionSettleWait, undeliveredCompactionSettleWindow, undeliveredCompactionFallback = oldTick, oldSettle, oldWindow, oldFallback
	})

	c, h := newBook(t)
	var mu sync.Mutex
	var attempts []time.Time
	h.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		if method != assistantwire.DeviceSessionSend {
			return nil, nil
		}
		mu.Lock()
		attempts = append(attempts, time.Now())
		mu.Unlock()
		return nil, compactionRefusal()
	})

	c.Seen(seenCompaction(proto.CompactionRunning))
	c.Seen(seenCompaction(proto.CompactionDone))
	if _, err := c.KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{
		MachineID: "server", SessionID: "conv1",
		Params: map[string]any{"text": "stuck compact", "client_msg_id": "msg-stuck"},
		Human:  true, Lang: "en", Code: assistantwire.CodeConversationCompacting,
	}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Loop(ctx); close(done) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("Loop did not stop after ctx cancellation")
		}
	}()

	// Run past the window plus one low-frequency retry, then inspect the spacing of the last attempts.
	time.Sleep(1500 * time.Millisecond) // sleep-ok: wall-clock window needed to measure real retry spacing
	mu.Lock()
	got := append([]time.Time(nil), attempts...)
	mu.Unlock()
	if len(got) < 4 {
		t.Fatalf("attempts = %d, want several short settle retries before the window elapses", len(got))
	}
	last := got[len(got)-2:]
	if gap := last[1].Sub(last[0]); gap < 350*time.Millisecond {
		t.Fatalf("late retry gap %v, want the ~500ms fallback after the settle window", gap)
	}
}

// Multiple kept messages go out FIFO exactly once when the node settles; the loop's deadline timer must not duplicate.
func TestLoopDeliversQueuedMessagesInOrderOnce(t *testing.T) {
	oldTick, oldSettle := undeliveredTick, undeliveredCompactionSettleWait
	undeliveredTick = time.Hour
	undeliveredCompactionSettleWait = 100 * time.Millisecond
	t.Cleanup(func() { undeliveredTick, undeliveredCompactionSettleWait = oldTick, oldSettle })

	c, h := newBook(t)
	var mu sync.Mutex
	var sent []string
	tries := map[string]int{}
	h.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
		if method != assistantwire.DeviceSessionSend {
			return nil, nil
		}
		p := params.(map[string]any)
		id, _ := p["client_msg_id"].(string)
		mu.Lock()
		defer mu.Unlock()
		tries[id]++
		if id == "msg-a" && tries[id] == 1 {
			return nil, compactionRefusal()
		}
		sent = append(sent, id)
		return nil, nil
	})

	c.Seen(seenCompaction(proto.CompactionDone))
	for _, id := range []string{"msg-a", "msg-b"} {
		if _, err := c.KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{
			MachineID: "server", SessionID: "conv1",
			Params: map[string]any{"text": id, "client_msg_id": id},
			Human:  true, Lang: "en", Code: assistantwire.CodeConversationCompacting,
		}); err != nil {
			t.Fatal(err)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Loop(ctx); close(done) }()
	defer cancel()

	waitFor(t, 3*time.Second, "both queued messages to go out", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(sent) == 2
	})
	mu.Lock()
	got := append([]string(nil), sent...)
	mu.Unlock()
	if len(got) != 2 || got[0] != "msg-a" || got[1] != "msg-b" {
		t.Fatalf("delivery order = %v, want [msg-a msg-b] exactly once", got)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Loop did not stop")
	}
}

// When a pass itself takes time (the send call blocks), the wait after it must be measured from the wall clock to
// NextAt, not from the pass start: otherwise the pass duration is waited a second time and a settle retry lands late.
func TestLoopDeadlineWaitExcludesPassDuration(t *testing.T) {
	oldTick, oldSettle, oldMin := undeliveredTick, undeliveredCompactionSettleWait, undeliveredLoopMinWait
	undeliveredTick = time.Hour
	undeliveredCompactionSettleWait = 500 * time.Millisecond
	undeliveredLoopMinWait = 10 * time.Millisecond
	t.Cleanup(func() {
		undeliveredTick, undeliveredCompactionSettleWait, undeliveredLoopMinWait = oldTick, oldSettle, oldMin
	})

	c, h := newBook(t)
	var mu sync.Mutex
	var firstStart, firstEnd, secondStart time.Time
	sends := 0
	slow := time.NewTimer(300 * time.Millisecond)
	t.Cleanup(func() { slow.Stop() })
	h.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		if method != assistantwire.DeviceSessionSend {
			return nil, nil
		}
		mu.Lock()
		sends++
		n := sends
		if n == 1 {
			firstStart = time.Now()
		} else if n == 2 {
			secondStart = time.Now()
		}
		mu.Unlock()
		if n == 1 {
			<-slow.C
			mu.Lock()
			firstEnd = time.Now()
			mu.Unlock()
			return nil, compactionRefusal()
		}
		return nil, nil
	})

	// The list already reports compaction ended, so the refusal after the slow send uses the short settle window.
	c.Seen(seenCompaction(proto.CompactionDone))
	if _, err := c.KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{
		MachineID: "server", SessionID: "conv1",
		Params: map[string]any{"text": "slow pass", "client_msg_id": "msg-slow"},
		Human:  true, Lang: "en", Code: assistantwire.CodeConversationCompacting,
	}); err != nil {
		t.Fatal(err)
	}
	b := &c.undelivered
	b.mu.Lock()
	b.st["conv1"][0].NextAt = time.Now().Add(-time.Second)
	// Drop the wake KeepUndelivered queued: otherwise the loop's first select takes it and runs an empty pass that
	// hides the difference between waiting from pass start and waiting from pass end.
	if b.wake != nil {
		select {
		case <-b.wake:
		default:
		}
	}
	b.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Loop(ctx); close(done) }()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("Loop did not stop after ctx cancellation")
		}
	}()

	waitFor(t, 2*time.Second, "the retry after the slow pass", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return sends >= 2
	})
	cancel()
	<-done

	mu.Lock()
	second, end, start := secondStart, firstEnd, firstStart
	mu.Unlock()
	if second.IsZero() || end.IsZero() {
		t.Fatalf("missing timings: firstEnd=%v secondStart=%v", end, second)
	}
	// The refusal sets NextAt one settle interval after the slow call returns; the timer must fire about then.
	// Waiting from the pass start instead adds the ~300ms pass duration and pushes the gap past the upper bound.
	gap := second.Sub(end)
	if gap < 380*time.Millisecond || gap > 650*time.Millisecond {
		t.Fatalf("retry gap after pass end = %v (pass took %v), want ~500ms; deadline wait must not include the pass", gap, end.Sub(start))
	}
}

// A conversation disabled by health settings keeps its expired NextAt and is not sent, but the loop must not treat
// that stale deadline as a zero-interval wake: it keeps the global tick cadence until the conversation is enabled
// again and the message goes out (review finding: busy spin).
func TestLoopDisabledConversationDoesNotSpin(t *testing.T) {
	oldTick, oldMin := undeliveredTick, undeliveredLoopMinWait
	undeliveredTick = 100 * time.Millisecond
	undeliveredLoopMinWait = 10 * time.Millisecond
	t.Cleanup(func() { undeliveredTick, undeliveredLoopMinWait = oldTick, oldMin })

	c, h := newBook(t)
	var mu sync.Mutex
	sent := 0
	h.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		if method != assistantwire.DeviceSessionSend {
			return nil, nil
		}
		mu.Lock()
		sent++
		mu.Unlock()
		return nil, nil
	})
	_, err := c.KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{
		MachineID: "server", SessionID: "conv1",
		Params: map[string]any{"text": "disabled", "client_msg_id": "msg-disabled"},
		Human:  true, Lang: "en", Code: assistantwire.CodeConversationCompacting,
	})
	if err != nil {
		t.Fatal(err)
	}
	h.setConversationDisabled(true)
	b := &c.undelivered
	b.mu.Lock()
	b.st["conv1"][0].NextAt = time.Now().Add(-time.Second)
	b.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Loop(ctx); close(done) }()

	time.Sleep(400 * time.Millisecond) // sleep-ok: wall-clock window needed to detect a zero-interval busy loop
	checks := h.conversationDisabledChecks()
	if checks > 12 {
		cancel()
		<-done
		t.Fatalf("disabled conversation evaluated %d times in 400ms, want at most the tick cadence (~4)", checks)
	}

	// Enabling it again delivers the still-kept message without any state change or wake.
	h.setConversationDisabled(false)
	waitFor(t, 2*time.Second, "the message to be sent after re-enable", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return sent >= 1
	})
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Loop did not stop after ctx cancellation")
	}
	mu.Lock()
	n := sent
	mu.Unlock()
	if n != 1 {
		t.Fatalf("send calls after re-enable = %d, want 1", n)
	}
	if c.HasKept(context.Background(), "conv1", "msg-disabled") {
		t.Fatal("message still kept after delivery")
	}
}

// When saving a refusal's new NextAt fails (database write error), the deadline stays in the past and the loop must
// not spin on it: the in-doubt look repeats only at the global tick cadence. Once writes recover, the look saves its
// next deadline and the loop settles to that future time instead of iterating continuously.
func TestLoopSaveFailureDoesNotSpinAndRecovers(t *testing.T) {
	oldTick, oldMin := undeliveredTick, undeliveredLoopMinWait
	undeliveredTick = 100 * time.Millisecond
	undeliveredLoopMinWait = 10 * time.Millisecond
	t.Cleanup(func() { undeliveredTick, undeliveredLoopMinWait = oldTick, oldMin })

	c, h := newBook(t)
	var mu sync.Mutex
	items := 0
	h.HandleCalls(func(_ context.Context, _, method string, _ any) (any, error) {
		switch method {
		case assistantwire.DeviceSessionSend:
			// The try mark was saved before the call; fail every later write so the refusal/look updates roll back
			// and NextAt stays in the past.
			h.MemStore().FailPuts(errSyntheticSaveFailure)
			return nil, compactionRefusal()
		case assistantwire.DeviceSessionItems:
			mu.Lock()
			items++
			mu.Unlock()
		}
		return nil, nil
	})

	_, err := c.KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{
		MachineID: "server", SessionID: "conv1",
		Params: map[string]any{"text": "save fail", "client_msg_id": "msg-savefail"},
		Human:  true, Lang: "en", Code: assistantwire.CodeConversationCompacting,
	})
	if err != nil {
		t.Fatal(err)
	}
	b := &c.undelivered
	b.mu.Lock()
	b.st["conv1"][0].NextAt = time.Now().Add(-time.Second)
	b.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Loop(ctx); close(done) }()

	time.Sleep(400 * time.Millisecond) // sleep-ok: wall-clock window needed to detect a zero-interval busy loop
	mu.Lock()
	n := items
	mu.Unlock()
	if n > 8 {
		cancel()
		<-done
		t.Fatalf("transcript look calls %d in 400ms while saves fail, want at most the tick cadence", n)
	}

	// Writes recover: the next look persists a future NextAt, so the loop stops looking on every iteration.
	h.MemStore().FailPuts(nil)
	time.Sleep(400 * time.Millisecond) // sleep-ok: observation window for the cadence to settle after recovery
	mu.Lock()
	recovered := items
	mu.Unlock()
	if recovered-n > 3 {
		cancel()
		<-done
		t.Fatalf("look calls grew from %d to %d after writes recovered, want the cadence to settle", n, recovered)
	}
	q, ok := c.Views(context.Background())
	if !ok || len(q["conv1"]) != 1 {
		t.Fatalf("kept row missing after recovery: %v", q)
	}
	if !q["conv1"][0].NextAt.After(time.Now()) {
		t.Fatalf("NextAt %v not in the future after a successful look", q["conv1"][0].NextAt)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Loop did not stop after ctx cancellation")
	}
}

var errSyntheticSaveFailure = errSynthetic("synthetic settings write failure")

type errSynthetic string

func (e errSynthetic) Error() string { return string(e) }

func TestLoopDeadlineExpiresDuringAnotherSend(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, h := newBook(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		for _, id := range []string{"slow", "waiting"} {
			if _, err := c.KeepUndelivered(ctx, assistantwire.KeepUndeliveredParams{
				MachineID: "server", SessionID: id, Human: true,
				Params: map[string]any{"text": id, "client_msg_id": id},
			}); err != nil {
				t.Fatal(err)
			}
		}
		b := &c.undelivered
		now := time.Now()
		b.st["slow"][0].NextAt = now
		b.st["waiting"][0].NextAt = now.Add(time.Second)
		// Start with no queued wake so only the loop timer can trigger the retry.
		b.wake = nil

		var finished time.Time
		retried := make(chan time.Time, 1)
		h.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
			if method == assistantwire.DeviceSessionSend {
				switch params.(map[string]any)["client_msg_id"] {
				case "slow":
					<-time.After(2 * time.Second)
					finished = time.Now()
				case "waiting":
					retried <- time.Now()
				}
			}
			return nil, nil
		})
		go c.Loop(ctx)
		select {
		case at := <-retried:
			if gap := at.Sub(finished); gap != undeliveredLoopMinWait {
				t.Fatalf("retry after slow send took %v, want %v", gap, undeliveredLoopMinWait)
			}
		case <-time.After(2 * undeliveredTick):
			t.Fatal("no retry after slow send")
		}
	})
}
