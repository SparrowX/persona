package undelivered

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

// The loop calls ReapSupervisorSettles once at the end of every pass, even an empty one.
type deadlineHost struct {
	*fakeHost
	start time.Time
	ends  []time.Duration
}

func (h *deadlineHost) ReapSupervisorSettles(time.Time) {
	h.ends = append(h.ends, time.Since(h.start))
}

func TestLoopRetryDeadlineProperties(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Keep rapid from reading testing.T.Deadline inside the virtual clock.
		type virtualTB struct{ *testing.T }
		rapid.Check(virtualTB{t}, func(rt *rapid.T) {
			type queue struct {
				session string
				due     time.Duration
				ids     []string
			}
			_, base := newBook(t)
			h := &deadlineHost{fakeHost: base, start: time.Now()}
			c := New(h, h.mu)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			// One queue starts immediately. The others can tie, expire during a
			// send, or still be in the future when all current sends finish.
			queues := make([]queue, rapid.IntRange(2, 5).Draw(rt, "sessions"))
			cost := make(map[string]time.Duration)
			for i := range queues {
				q := &queues[i]
				q.session = fmt.Sprintf("session-%d", i)
				if i > 0 {
					q.due = time.Duration(rapid.IntRange(1, 30).Draw(rt, "deadline")) * 50 * time.Millisecond
				}
				n := rapid.IntRange(2, 4).Draw(rt, "messages")
				for j := range n {
					id := fmt.Sprintf("msg-%d-%d", i, j)
					q.ids = append(q.ids, id)
					cost[id] = time.Duration(rapid.IntRange(1, 10).Draw(rt, "send")) * 50 * time.Millisecond
					p := assistantwire.KeepUndeliveredParams{
						MachineID: "server", SessionID: q.session, Human: true,
						Params: map[string]any{"text": id, "client_msg_id": id},
					}
					if j > 0 {
						p.Code = assistantwire.CodeUndeliveredAhead
					}
					if _, err := c.KeepUndelivered(ctx, p); err != nil {
						rt.Fatal(err)
					}
				}
				c.undelivered.st[q.session][0].NextAt = h.start.Add(q.due)
			}
			c.undelivered.wake = nil // only the timer may start another pass

			type send struct {
				id string
				at time.Duration
			}
			// Model batches in deadline order. Queues run concurrently, but
			// each queue drains serially, so its slowest peer sets the barrier.
			slices.SortFunc(queues, func(a, b queue) int { return cmp.Compare(a.due, b.due) })
			want := make(map[string][]send)
			var ends []time.Duration
			var start, end time.Duration
			for _, q := range queues {
				if q.due > start {
					ends = append(ends, end)
					start = max(q.due, end+undeliveredLoopMinWait)
				}
				at := start
				for _, id := range q.ids {
					want[q.session] = append(want[q.session], send{id, at})
					at += cost[id]
				}
				end = max(end, at)
			}
			// Observe one idle tick after draining. Extra passes reveal a spin
			// even when there are no messages left to send.
			ends = append(ends, end, end+undeliveredTick)

			var mu sync.Mutex
			got := make(map[string][]send)
			h.HandleCalls(func(_ context.Context, _, method string, params any) (any, error) {
				if method == assistantwire.DeviceSessionSend {
					p := params.(map[string]any)
					sid := p["session_id"].(string)
					id := p["client_msg_id"].(string)
					mu.Lock()
					got[sid] = append(got[sid], send{id, time.Since(h.start)})
					mu.Unlock()
					<-time.After(cost[id])
				}
				return nil, nil
			})
			done := make(chan struct{})
			go func() { defer close(done); c.Loop(ctx) }()
			<-time.After(end + undeliveredTick + time.Millisecond)
			cancel()
			<-done

			for _, q := range queues {
				if !slices.Equal(got[q.session], want[q.session]) {
					rt.Fatalf("%s sends = %v, want %v", q.session, got[q.session], want[q.session])
				}
			}
			if len(got) != len(want) || !slices.Equal(h.ends, ends) {
				rt.Fatalf("sessions = %d, pass ends = %v, want %d and %v", len(got), h.ends, len(want), ends)
			}
		})
	})
}
