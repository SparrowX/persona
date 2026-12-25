package undelivered

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A node that refuses a send with CodeConversationBusy but reason="compacting" (its process is compacting while
// its information categories are stale or a role change needs a restart) is the same compaction wait as the
// CodeConversationCompacting code: the message is kept with WaitCompaction, not WaitIdle, and a retry during
// compaction uses the compaction fallback without inflating Attempts.
func TestBusyCompactingReasonWaitsForCompaction(t *testing.T) {
	c, h := newBook(t)
	kept, err := c.KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{
		MachineID: "server", SessionID: "conv1",
		Params: map[string]any{"text": "during compact", "client_msg_id": "msg-busy-compact"},
		Human:  true, Lang: "en", Code: assistantwire.CodeConversationBusy, Reason: assistantwire.BusyReasonCompacting,
	})
	if err != nil {
		t.Fatal(err)
	}
	if kept.State != proto.UndeliveredWaiting || !kept.Queued {
		t.Fatalf("kept = %+v, want waiting and queued", kept)
	}
	q, _ := c.Views(context.Background())
	row := q["conv1"][0]
	if !row.WaitCompaction || row.WaitIdle || row.Attempts != 1 {
		t.Fatalf("kept %+v, want WaitCompaction=true WaitIdle=false Attempts=1", row)
	}
	if kept.Error != i18n.T(i18n.En, "assistant-undelivered.compacting") {
		t.Fatalf("error %q, want the compaction line", kept.Error)
	}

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
			return nil, &rpc.Error{Code: assistantwire.CodeConversationBusy, Message: "compacting",
				Data: json.RawMessage(`{"reason":"compacting"}`)}
		}
		return nil, nil
	})

	running := assistantwire.DeviceSessions{MachineID: "server", Sessions: []proto.Session{{
		SessionID: "conv1", Status: proto.StatusIdle, Compaction: &proto.Compaction{State: proto.CompactionRunning},
	}}}
	c.Seen(running)
	c.undeliveredPass(context.Background(), time.Now().Add(15*time.Second))
	if got := tries; got != 0 {
		t.Fatalf("tries = %d while compaction runs, want 0", got)
	}

	// The fallback try is refused with busy+compacting again: no Attempts inflation, no busy backoff.
	c.undeliveredPass(context.Background(), time.Now().Add(c.KeptCompactionWait()+time.Second))
	q, _ = c.Views(context.Background())
	row = q["conv1"][0]
	if !row.WaitCompaction || row.WaitIdle || row.Attempts != 1 {
		t.Fatalf("after compacting fallback try: %+v", row)
	}
	if got := tries; got != 1 {
		t.Fatalf("tries = %d, want one fallback try", got)
	}

	// Compaction settles: the first settled list wakes it immediately and the next try goes in.
	c.Seen(assistantwire.DeviceSessions{MachineID: "server", Sessions: []proto.Session{{
		SessionID: "conv1", Status: proto.StatusIdle, Compaction: &proto.Compaction{State: proto.CompactionDone},
	}}})
	c.undeliveredPass(context.Background(), time.Now())
	if got := tries; got != 2 {
		t.Fatalf("tries = %d, want immediate delivery after compaction settled", got)
	}
	if c.HasKept(context.Background(), "conv1", "msg-busy-compact") {
		t.Fatal("still kept after delivery")
	}
}

// After the session list reports compaction done, the node may still clear its in-process compaction flag a moment
// later (the command's result event). A refusal that still carries reason=compacting then must not park the message
// for the 60s fallback: it retries on a short settle interval without inflating Attempts, and the next try goes in.
func TestCompactionDoneRefusalRetriesOnSettleInterval(t *testing.T) {
	c, h := newBook(t)
	_, err := c.KeepUndelivered(context.Background(), assistantwire.KeepUndeliveredParams{
		MachineID: "server", SessionID: "conv1",
		Params: map[string]any{"text": "after compact", "client_msg_id": "msg-settle"},
		Human:  true, Lang: "en", Code: assistantwire.CodeConversationCompacting,
	})
	if err != nil {
		t.Fatal(err)
	}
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
			return nil, &rpc.Error{Code: assistantwire.CodeConversationBusy, Message: "compacting",
				Data: json.RawMessage(`{"reason":"compacting"}`)}
		}
		return nil, nil
	})

	running := assistantwire.DeviceSessions{MachineID: "server", Sessions: []proto.Session{{
		SessionID: "conv1", Status: proto.StatusIdle, Compaction: &proto.Compaction{State: proto.CompactionRunning},
	}}}
	done := assistantwire.DeviceSessions{MachineID: "server", Sessions: []proto.Session{{
		SessionID: "conv1", Status: proto.StatusIdle, Compaction: &proto.Compaction{State: proto.CompactionDone},
	}}}
	c.Seen(running)
	c.Seen(done)
	c.undeliveredPass(context.Background(), time.Now())

	q, _ := c.Views(context.Background())
	row := q["conv1"][0]
	if !row.WaitCompaction || row.Attempts != 1 {
		t.Fatalf("after done-list refusal: %+v, want waiting compaction, no attempt inflation", row)
	}
	now := time.Now()
	if row.NextAt.Before(now.Add(2*time.Second)) || row.NextAt.After(now.Add(10*time.Second)) {
		t.Fatalf("NextAt %v, want a short settle retry (~3s), not the 60s fallback", row.NextAt)
	}

	// Before the short interval elapses, no try.
	c.undeliveredPass(context.Background(), now.Add(1*time.Second))
	if got := tries; got != 1 {
		t.Fatalf("tries = %d, want the one refused try only", got)
	}
	// After it elapses the node is settled: the message goes in once.
	c.undeliveredPass(context.Background(), now.Add(4*time.Second))
	if got := tries; got != 2 {
		t.Fatalf("tries = %d, want one delivery try after the settle interval", got)
	}
	if c.HasKept(context.Background(), "conv1", "msg-settle") {
		t.Fatal("still kept after delivery")
	}
}
