package hub

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/hub/extterminal/socketflow"
)

type gatedSocket struct {
	gate    chan struct{}
	mu      sync.Mutex
	written []int64 // event_seq of each message written, 0 for a message without one
}

func (s *gatedSocket) Write(ctx context.Context, _ websocket.MessageType, b []byte) error {
	s.mu.Lock()
	first := len(s.written) == 0
	var msg struct {
		Seq int64 `json:"event_seq"`
	}
	_ = json.Unmarshal(b, &msg)
	s.written = append(s.written, msg.Seq)
	s.mu.Unlock()
	if first {
		select {
		case <-s.gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}
func (s *gatedSocket) Ping(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}
func (s *gatedSocket) seqs() []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]int64(nil), s.written...)
}

func TestHeartbeatDroppedClientIsWrittenNothingPastTheGap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		h := &Hub{clients: map[*client]struct{}{}}
		c := &client{out: make(chan []byte, 2), meta: clientMeta{updates: make(chan heartbeatConfig), done: ctx.Done()}}
		addTestClient(h, c)
		s := &gatedSocket{gate: make(chan struct{})}
		go func() { _ = c.writeWS(ctx, s, func(heartbeatConfig) {}) }()
		send := func() {
			h.broadcastRaw("notice", []byte(`{"type":"notice"}`))
			synctest.Wait()
		}
		send() // 1: taken by the writer, whose write hangs
		send() // 2 and 3 fill the queue
		send()
		requireThat(t, !c.dropped.Load(), "dropped before the queue was full")
		send() // 4 does not fit: lost, the client is dropped
		requireThat(t, c.dropped.Load(), "a client whose queue was full was not dropped")
		close(s.gate)
		synctest.Wait()
		send() // 5 would fit again now that the writer drains the queue
		got := s.seqs()
		for i, seq := range got {
			requireThat(t, seq == int64(i+1), "written event_seqs %v: not contiguous from 1, a resume from the last would skip what is missing", got)
		}
		requireThat(t, len(got) == 1, "written event_seqs %v after the drop, want only [1], the write in flight", got)
	})
}
func TestControlBackpressureStillDropsDeadConnection(t *testing.T) {
	h := &Hub{}
	c := &client{hub: h, out: make(chan []byte, 1)}
	c.terminal = socketflow.NewTerminalQueue(1, 64, &h.traffic.flow)
	c.terminal.Open("view")
	requireThat(t, c.queue([]byte(`{"type":"interaction","id":1}`)), "first control frame")
	requireThat(t, !c.queue([]byte(`{"type":"interaction","id":2}`)), "full control queue admission")
	requireThat(t, c.dropped.Load(), "a dead non-terminal connection must retain dropSlow protection")
	requireThat(t, c.terminal.Push("view", []byte("late")) == socketflow.FrameRejected, "terminal queue outlived its closed connection")
	c.dropSlow()
	got := h.traffic.flow.Snapshot()
	requireThat(t, got.DropSlowTotal == 1, "dropSlow counted %d times", got.DropSlowTotal)
}
