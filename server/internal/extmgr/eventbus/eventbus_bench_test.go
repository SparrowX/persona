package eventbus

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func benchEBTopic(b *testing.B) string {
	b.Helper()
	topics := HostTopics()
	if len(topics) == 0 {
		b.Fatal("no host topics are registered")
	}
	return topics[0]
}

// BenchmarkRapidEventBusDurableEnqueueAck measures the durable recording path: JSON payload encode,
// pending queue bookkeeping, state snapshot and store save, then the delivery acknowledgement.
func BenchmarkRapidEventBusDurableEnqueueAck(b *testing.B) {
	topic := benchEBTopic(b)
	store := NewMemoryStore()
	cfg := NewSubscriber("bench/kb", "bench", []string{topic}, func(context.Context, string, map[string]any) error {
		return nil
	}).WithDurable().WithQueue(64)
	sub := &subscription{cfg: cfg, capacity: 64, nextSeq: 1, wake: make(chan struct{}, 1)}
	bus := &Bus{store: store, ctx: context.Background(), now: time.Now, logf: func(string, ...any) {}}
	payload := map[string]any{"kind": "people", "id": "example-person", "what": "metadata", "n": 1}
	var sink uint64
	b.ReportAllocs()
	for b.Loop() {
		bus.enqueue(sub, topic, payload)
		rec, gap, ok := sub.peek()
		if !ok || gap != nil {
			b.Fatalf("peek() = (%+v, %+v, %v), want a record", rec, gap, ok)
		}
		sub.ack(rec.seq)
		sink += sub.delivered
	}
	if sink == 0 {
		b.Fatal("no durable delivery acknowledged")
	}
}

// BenchmarkRapidEventBusReplayRestore measures replaying a retained subscription state: restoring the
// cloned pending records and draining them in sequence order.
func BenchmarkRapidEventBusReplayRestore(b *testing.B) {
	topic := "kb.changed"
	const pendingN = 64
	state := Subscription{
		id: "bench/replay", extension: "bench", topics: []string{topic}, durable: true,
		nextSeq: pendingN + 1, delivered: 0, floor: 0,
	}
	for i := range pendingN {
		seq := uint64(i + 1)
		state.pending = append(state.pending, Record{
			seq: seq, topic: topic,
			payload: json.RawMessage(fmt.Sprintf(`{"tag":"e%d","kind":"people","id":"example-person"}`, seq)),
			at:      time.Unix(1, 0).UTC(),
		})
	}
	cfg := NewSubscriber("bench/replay", "bench", []string{topic}, func(context.Context, string, map[string]any) error {
		return nil
	}).WithDurable().WithQueue(256)
	var sink int
	b.ReportAllocs()
	for b.Loop() {
		sub := &subscription{cfg: cfg, capacity: 256, wake: make(chan struct{}, 1)}
		sub.restore(state)
		drained := 0
		for {
			rec, gap, ok := sub.peek()
			if !ok {
				break
			}
			if gap != nil {
				b.Fatalf("unexpected gap %+v during replay", gap)
			}
			sub.ack(rec.seq)
			drained++
		}
		if drained != pendingN || sub.delivered != pendingN {
			b.Fatalf("drained %d (delivered %d), want %d", drained, sub.delivered, pendingN)
		}
		sink += drained
	}
	if sink == 0 {
		b.Fatal("no replay progress")
	}
}

// BenchmarkRapidEventBusPublishLive measures the synchronous live wire: topic filter, subscriber
// snapshot, guard check and notifier call.
func BenchmarkRapidEventBusPublishLive(b *testing.B) {
	topic := benchEBTopic(b)
	bus := New(nil)
	defer bus.Close()
	deliveries := 0
	payload := map[string]any{"kind": "people", "id": "example-person", "what": "metadata", "n": 1}
	if err := bus.Subscribe(context.Background(), NewSubscriber("bench/live", "bench", []string{topic},
		func(context.Context, string, map[string]any) error {
			deliveries++
			return nil
		}).WithGuard(func(string) error { return nil })); err != nil {
		b.Fatalf("Subscribe() error = %v", err)
	}
	b.ReportAllocs()
	for b.Loop() {
		bus.Publish(topic, payload)
	}
	if deliveries == 0 {
		b.Fatal("no live delivery")
	}
}
