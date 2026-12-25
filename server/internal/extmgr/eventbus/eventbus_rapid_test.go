package eventbus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// rapidEBEvent is one accepted delivery recorded by rapidEBRecorder.
type rapidEBEvent struct {
	event  string
	params map[string]any
}

// rapidEBRecorder accepts deliveries and can fail the first notify attempt to exercise retry.
type rapidEBRecorder struct {
	mu        sync.Mutex
	events    []rapidEBEvent
	failFirst bool
	failed    bool
	attempts  int
}

func (r *rapidEBRecorder) notify(_ context.Context, event string, params map[string]any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.attempts++
	if r.failFirst && !r.failed {
		r.failed = true
		return errors.New("rapid: transient notify failure")
	}
	cp := make(map[string]any, len(params))
	for k, v := range params {
		cp[k] = v
	}
	r.events = append(r.events, rapidEBEvent{event: event, params: cp})
	return nil
}

func (r *rapidEBRecorder) snapshot() []rapidEBEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]rapidEBEvent(nil), r.events...)
}

func (r *rapidEBRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.events)
}

// rapidEBSubState reads a registered subscription's in-memory delivery progress. Persisted
// store state is not used for progress waits because saves can race with delivery acknowledgements.
func rapidEBSubState(bus *Bus, id string) (delivered uint64, pending int, nextSeq uint64, ok bool) {
	bus.mu.Lock()
	s := bus.subs[id]
	bus.mu.Unlock()
	if s == nil {
		return 0, 0, 0, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.delivered, len(s.pending), s.nextSeq, true
}

// rapidEBFailer is the subset of *testing.T and *rapid.T used by shared
// deterministic witness checks and polling helpers.
type rapidEBFailer interface {
	Helper()
	Fatal(args ...any)
	Fatalf(format string, args ...any)
}

// rapidEBWait polls cond with short timers so it stays within the sleep ratchet.
func rapidEBWait(t rapidEBFailer, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		if cond() {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		<-time.After(time.Millisecond)
	}
}

func rapidEBHostTopics(t *testing.T) []string {
	t.Helper()
	topics := HostTopics()
	if len(topics) == 0 {
		t.Fatal("no host topics are registered")
	}
	return topics
}

func rapidEBValidate(id, ext string, topics []string, notifyNil bool) error {
	switch {
	case id == "" || len(id) > 128:
		return ErrInvalidSubscription
	case ext == "" || len(ext) > 64:
		return ErrInvalidSubscription
	case len(topics) == 0:
		return ErrInvalidSubscription
	case notifyNil:
		return ErrInvalidSubscription
	}
	for _, topic := range topics {
		if !IsHostTopic(topic) {
			return ErrInvalidSubscription
		}
	}
	if strings.ContainsAny(id, " \t\r\n") {
		return ErrInvalidSubscription
	}
	return nil
}

// TestRapidEventBusSubscriptionContract checks the validation contract, live-wire filtering and
// the durable opt-in (no store, duplicate registration, closed bus).
func TestRapidEventBusSubscriptionContract(t *testing.T) {
	hostTopics := rapidEBHostTopics(t)
	topicPool := append([]string(nil), hostTopics[:min(2, len(hostTopics))]...)

	rapid.Check(t, func(rt *rapid.T) {
		id := rapid.SampledFrom([]string{"", "a", "ex/kb", "x y", "tab\tid", strings.Repeat("a", 128), strings.Repeat("a", 129)}).Draw(rt, "id")
		ext := rapid.SampledFrom([]string{"", "ex", "ext_1", strings.Repeat("e", 64), strings.Repeat("e", 65)}).Draw(rt, "extension")
		topics := rapid.SampledFrom([][]string{
			nil,
			{},
			{topicPool[0]},
			topicPool,
			{topicPool[0], topicPool[0]},
			{"not.a.host.topic"},
			{topicPool[0], "not.a.host.topic"},
			{""},
		}).Draw(rt, "topics")
		notifyNil := rapid.Bool().Draw(rt, "notifyNil")
		durable := rapid.Bool().Draw(rt, "durable")
		storeNil := rapid.Bool().Draw(rt, "storeNil")

		cfg := NewSubscriber(id, ext, topics, func(context.Context, string, map[string]any) error { return nil })
		if notifyNil {
			cfg = NewSubscriber(id, ext, topics, nil)
		}
		if durable {
			cfg = cfg.WithDurable()
		}
		wantErr := rapidEBValidate(id, ext, topics, notifyNil)
		expectedStore := NewMemoryStore()
		var store Store
		if !storeNil {
			store = expectedStore
		}
		bus := New(store)

		err := bus.Subscribe(context.Background(), cfg)
		switch {
		case wantErr != nil:
			if !errors.Is(err, wantErr) {
				rt.Fatalf("Subscribe validation error = %v, want %v", err, wantErr)
			}
		case durable && storeNil:
			if !errors.Is(err, ErrNoStore) {
				rt.Fatalf("Subscribe durable without store error = %v, want ErrNoStore", err)
			}
		case durable:
			if err != nil {
				rt.Fatalf("Subscribe durable error = %v", err)
			}
			if got := bus.DurableSubscriptions(); got != 1 {
				rt.Fatalf("DurableSubscriptions() = %d, want 1", got)
			}
			if again := bus.Subscribe(context.Background(), cfg); !errors.Is(again, ErrInvalidSubscription) {
				rt.Fatalf("duplicate Subscribe error = %v, want ErrInvalidSubscription", again)
			}
			bus.Close()
			closedBus := New(store)
			if closedErr := func() error { closedBus.Close(); return closedBus.Subscribe(context.Background(), cfg) }(); !errors.Is(closedErr, ErrClosed) {
				rt.Fatalf("Subscribe after Close error = %v, want ErrClosed", closedErr)
			}
			// A durable subscription with a valid config persists its initial state exactly once.
			if _, ok := expectedStore.state(id); !ok {
				rt.Fatalf("durable subscription %q did not persist initial state", id)
			}
		default:
			if err != nil {
				rt.Fatalf("Subscribe live error = %v", err)
			}
			if got := bus.DurableSubscriptions(); got != 0 {
				rt.Fatalf("DurableSubscriptions() = %d, want 0", got)
			}
			rec := &rapidEBRecorder{}
			// Re-register through a fresh bus so the recorder can observe synchronous live delivery.
			liveBus := New(expectedStore)
			liveCfg := NewSubscriber(id, ext, topics, rec.notify)
			if err := liveBus.Subscribe(context.Background(), liveCfg); err != nil {
				rt.Fatalf("live Subscribe error = %v", err)
			}
			var want []string
			for i, topic := range topics {
				payload := map[string]any{"tag": fmt.Sprintf("e%d", i)}
				liveBus.Publish(topic, payload)
				if IsHostTopic(topic) {
					want = append(want, "event."+topic)
				}
			}
			liveBus.Publish("not.a.host.topic", map[string]any{"tag": "ignored"})
			got := rec.snapshot()
			if len(got) != len(want) {
				rt.Fatalf("live deliveries = %d (%v), want %d (%v)", len(got), got, len(want), want)
			}
			for i := range want {
				if got[i].event != want[i] || got[i].params["tag"] != fmt.Sprintf("e%d", i) {
					rt.Fatalf("live delivery %d = %+v, want %s e%d", i, got[i], want[i], i)
				}
			}
			if writes := expectedStore.writeCount(); writes != 0 {
				rt.Fatalf("live-only subscription wrote %d times to the store", writes)
			}
			liveBus.Close()
		}
		bus.Close()
	})
}

// TestRapidEventBusDurableOffsetReplay checks that a durable subscriber delivers exactly its
// matching host events in order, persists its offset, and retries a transient notify failure
// without losing or duplicating a delivery. Replay after a restart is covered by
// TestRapidEventBusSeededGapReplay.
func TestRapidEventBusDurableOffsetReplay(t *testing.T) {
	allTopics := rapidEBHostTopics(t)
	pool := append([]string(nil), allTopics[:min(3, len(allTopics))]...)

	rapid.Check(t, func(rt *rapid.T) {
		subTopics := rapid.SliceOfN(rapid.SampledFrom(pool), 1, len(pool)).Draw(rt, "subTopics")
		subSet := map[string]bool{}
		for _, topic := range subTopics {
			subSet[topic] = true
		}
		n := rapid.IntRange(1, 8).Draw(rt, "n")
		failFirst := rapid.Bool().Draw(rt, "failFirst")

		type published struct {
			topic  string
			tag    string
			match  bool
			mapper int
		}
		var pubs []published
		for i := range n {
			var topic string
			switch choice := rapid.IntRange(0, 9).Draw(rt, fmt.Sprintf("topicKind%d", i)); {
			case choice < 5:
				topic = subTopics[rapid.IntRange(0, len(subTopics)-1).Draw(rt, fmt.Sprintf("subTopic%d", i))]
			case choice < 8:
				topic = pool[rapid.IntRange(0, len(pool)-1).Draw(rt, fmt.Sprintf("poolTopic%d", i))]
			case choice < 9:
				topic = "custom.topic"
			default:
				topic = ""
			}
			pubs = append(pubs, published{
				topic: topic,
				tag:   fmt.Sprintf("p%d", i),
				match: IsHostTopic(topic) && subSet[topic],
			})
		}
		var wantTags []string
		for _, p := range pubs {
			if p.match {
				wantTags = append(wantTags, p.tag)
			}
		}

		store := NewMemoryStore()
		rec := &rapidEBRecorder{failFirst: failFirst}
		bus := New(store)
		cfg := NewSubscriber("rapid/sub", "rapid", subTopics, rec.notify).WithDurable()
		if err := bus.Subscribe(context.Background(), cfg); err != nil {
			rt.Fatalf("Subscribe() error = %v", err)
		}
		deliveredCount := 0
		for _, p := range pubs {
			bus.Publish(p.topic, map[string]any{"tag": p.tag})
			if p.match {
				deliveredCount++
				rapidEBWait(rt, "matching delivery", func() bool {
					return rec.count() == deliveredCount
				})
				rapidEBWait(rt, "in-memory delivery offset", func() bool {
					delivered, pending, nextSeq, ok := rapidEBSubState(bus, "rapid/sub")
					return ok && delivered == uint64(deliveredCount) && pending == 0 && nextSeq == uint64(deliveredCount+1)
				})
			}
		}
		got := rec.snapshot()
		if len(got) != len(wantTags) {
			rt.Fatalf("delivered %d events, want %d", len(got), len(wantTags))
		}
		for i, tag := range wantTags {
			var wantEvent string
			for _, p := range pubs {
				if p.tag == tag {
					wantEvent = "event." + p.topic
					break
				}
			}
			if got[i].event != wantEvent || got[i].params["tag"] != tag {
				rt.Fatalf("delivery %d = %+v, want %s %s", i, got[i], wantEvent, tag)
			}
		}
		delivered, pending, nextSeq, ok := rapidEBSubState(bus, "rapid/sub")
		if !ok || delivered != uint64(len(wantTags)) || pending != 0 || nextSeq != uint64(len(wantTags)+1) {
			rt.Fatalf("subscription state = delivered=%d pending=%d nextSeq=%d ok=%v, want %d 0 %d true",
				delivered, pending, nextSeq, ok, len(wantTags), len(wantTags)+1)
		}
		bus.Close()
	})
}

// TestRapidEventBusSubscriptionOverflowBookkeeping checks the bounded queue and gap state at the
// subscription level (no worker race): pending keeps the newest capacity events and floor advances
// to the last dropped sequence. Generated cases cover zero, one and multiple drops (0..5); every
// case asserts the exact gap range 1..dropped (when dropped > 0) and exactly-once coverage of every
// sequence 1..total across the delivered gap and retained events (Refs #40625).
func TestRapidEventBusSubscriptionOverflowBookkeeping(t *testing.T) {
	hostTopics := rapidEBHostTopics(t)
	topic := hostTopics[0]
	zeroDropHits, oneDropHits, multiDropHits := 0, 0, 0
	recordDrops := func(drops int) {
		switch {
		case drops == 0:
			zeroDropHits++
		case drops == 1:
			oneDropHits++
		default:
			multiDropHits++
		}
	}
	check := func(tb rapidEBFailer, capacity, drops int) {
		tb.Helper()
		total := capacity + drops

		cfg := NewSubscriber("rapid/overflow", "rapid", []string{topic},
			func(context.Context, string, map[string]any) error { return nil }).WithDurable().WithQueue(capacity)
		s := &subscription{cfg: cfg, capacity: capacity, nextSeq: 1, wake: make(chan struct{}, 1)}
		store := NewMemoryStore()
		bus := &Bus{store: store, ctx: context.Background(), now: time.Now, logf: func(string, ...any) {}}
		for i := 1; i <= total; i++ {
			bus.enqueue(s, topic, map[string]any{"tag": fmt.Sprintf("e%d", i)})
		}

		dropped := max(0, total-capacity)
		wantPending := min(total, capacity)
		if len(s.pending) != wantPending {
			tb.Fatalf("pending len = %d, want %d", len(s.pending), wantPending)
		}
		if s.floor != uint64(dropped) {
			tb.Fatalf("floor = %d, want %d", s.floor, dropped)
		}
		for i, rec := range s.pending {
			wantSeq := uint64(dropped + 1 + i)
			if rec.seq != wantSeq {
				tb.Fatalf("pending[%d].seq = %d, want %d", i, rec.seq, wantSeq)
			}
			var payload map[string]any
			if err := json.Unmarshal(rec.payload, &payload); err != nil ||
				payload["tag"] != fmt.Sprintf("e%d", wantSeq) {
				tb.Fatalf("pending[%d] payload = %s, want e%d", i, rec.payload, wantSeq)
			}
		}
		if dropped == 0 {
			if s.gap != nil {
				tb.Fatalf("gap = %+v without a drop", s.gap)
			}
		} else {
			if s.gap == nil {
				tb.Fatal("gap is nil after dropping events")
			}
			if s.gap.From() != 1 || s.gap.To() != uint64(dropped) {
				tb.Fatalf("gap = %d..%d, want exactly 1..%d", s.gap.From(), s.gap.To(), dropped)
			}
			if s.gap.Topics()[0] != topic {
				tb.Fatalf("gap topics = %v, want [%s]", s.gap.Topics(), topic)
			}
		}

		// The persisted state matches the in-memory subscription invariants.
		persisted, ok := store.state("rapid/overflow")
		if !ok {
			tb.Fatal("persisted state missing")
		}
		if persisted.nextSeq != uint64(total+1) || persisted.delivered != 0 ||
			persisted.floor != uint64(dropped) || len(persisted.pending) != wantPending {
			tb.Fatalf("persisted state = nextSeq=%d delivered=%d floor=%d pending=%d",
				persisted.nextSeq, persisted.delivered, persisted.floor, len(persisted.pending))
		}

		// JSON round trip keeps every retained field.
		raw, err := json.Marshal(persisted)
		if err != nil {
			tb.Fatalf("MarshalJSON error = %v", err)
		}
		var decoded Subscription
		if err := json.Unmarshal(raw, &decoded); err != nil {
			tb.Fatalf("UnmarshalJSON error = %v", err)
		}
		if decoded.ID() != persisted.ID() || decoded.Extension() != persisted.Extension() ||
			decoded.nextSeq != persisted.nextSeq || decoded.delivered != persisted.delivered ||
			decoded.floor != persisted.floor || len(decoded.pending) != len(persisted.pending) {
			tb.Fatalf("round trip mismatch: %+v vs %+v", decoded, persisted)
		}
		for i := range persisted.pending {
			if decoded.pending[i].seq != persisted.pending[i].seq ||
				decoded.pending[i].topic != persisted.pending[i].topic ||
				string(decoded.pending[i].payload) != string(persisted.pending[i].payload) {
				tb.Fatalf("round trip pending[%d] = %+v, want %+v", i, decoded.pending[i], persisted.pending[i])
			}
		}

		// Drain as the worker does: gap first, then retained events in order.
		covered := map[uint64]int{}
		deliveredSeq := uint64(0)
		if gap := s.gap; gap != nil {
			rec, gotGap, ok := s.peek()
			if !ok || gotGap == nil || rec.seq != 0 {
				tb.Fatalf("peek() = (%+v, %+v, %v), want gap first", rec, gotGap, ok)
			}
			for seq := gotGap.From(); seq <= gotGap.To(); seq++ {
				covered[seq]++
			}
			s.ackGap(gotGap.To())
			deliveredSeq = gotGap.To()
		}
		for {
			rec, gotGap, ok := s.peek()
			if !ok {
				break
			}
			if gotGap != nil {
				tb.Fatalf("unexpected second gap %+v", gotGap)
			}
			covered[rec.seq]++
			s.ack(rec.seq)
			deliveredSeq = rec.seq
		}
		if s.delivered != uint64(total) || deliveredSeq != uint64(total) {
			tb.Fatalf("drained delivered = %d/%d, want %d", s.delivered, deliveredSeq, total)
		}
		if s.floor != uint64(dropped) {
			tb.Fatalf("floor after drain = %d, want %d", s.floor, dropped)
		}
		if len(s.pending) != 0 || s.gap != nil {
			tb.Fatalf("after drain pending=%d gap=%v, want empty", len(s.pending), s.gap)
		}
		// Every sequence 1..total must be covered exactly once by the gap or retained deliveries.
		for seq := uint64(1); seq <= uint64(total); seq++ {
			if covered[seq] != 1 {
				tb.Fatalf("sequence %d covered %d times, want exactly once", seq, covered[seq])
			}
		}
	}

	// Deterministic witnesses guarantee every drop-count branch is exercised
	// before rapid.Check runs, so the hit guards cannot flake on generator output.
	for _, w := range []struct{ capacity, drops int }{
		{1, 0}, // zero drops
		{1, 1}, // one drop
		{1, 2}, // multiple drops at the smallest capacity
		{5, 5}, // multiple drops at the largest capacity
	} {
		recordDrops(w.drops)
		check(t, w.capacity, w.drops)
	}
	rapid.Check(t, func(rt *rapid.T) {
		capacity := rapid.IntRange(1, 5).Draw(rt, "capacity")
		drops := rapid.IntRange(0, 5).Draw(rt, "drops")
		recordDrops(drops)
		check(rt, capacity, drops)
	})
	if zeroDropHits == 0 || oneDropHits == 0 || multiDropHits == 0 {
		t.Fatalf("generated cases missed a drop count: drops=0 hit %d, drops=1 hit %d, drops>=2 hit %d",
			zeroDropHits, oneDropHits, multiDropHits)
	}
}

// TestRapidEventBusMultiDropGapFreezeReproPin verifies the EB-2 fix (Refs #40625, #40823): when
// more than one event is dropped before the gap is delivered, the gap widens monotonically to the
// full 1..dropped range instead of freezing at the first dropped sequence. Every sequence in
// 1..total is reported exactly once across the gap and the retained events.
func TestRapidEventBusMultiDropGapFreezeReproPin(t *testing.T) {
	hostTopics := rapidEBHostTopics(t)
	topic := hostTopics[0]

	rapid.Check(t, func(rt *rapid.T) {
		capacity := rapid.IntRange(1, 5).Draw(rt, "capacity")
		drops := rapid.IntRange(2, 3).Draw(rt, "drops")
		total := capacity + drops

		cfg := NewSubscriber("rapid/multidrop", "rapid", []string{topic},
			func(context.Context, string, map[string]any) error { return nil }).WithDurable().WithQueue(capacity)
		s := &subscription{cfg: cfg, capacity: capacity, nextSeq: 1, wake: make(chan struct{}, 1)}
		store := NewMemoryStore()
		bus := &Bus{store: store, ctx: context.Background(), now: time.Now, logf: func(string, ...any) {}}
		for i := 1; i <= total; i++ {
			bus.enqueue(s, topic, map[string]any{"tag": fmt.Sprintf("e%d", i)})
		}

		if len(s.pending) != capacity {
			rt.Fatalf("pending len = %d, want %d", len(s.pending), capacity)
		}
		if s.floor != uint64(drops) {
			rt.Fatalf("floor = %d, want %d", s.floor, drops)
		}
		if s.gap == nil {
			rt.Fatal("gap is nil after dropping events")
		}
		if s.gap.From() != 1 || s.gap.To() != uint64(drops) {
			rt.Fatalf("gap = %d..%d, want full 1..%d", s.gap.From(), s.gap.To(), drops)
		}
		if s.gap.Topics()[0] != topic {
			rt.Fatalf("gap topics = %v, want [%s]", s.gap.Topics(), topic)
		}

		// Drain as the worker does: gap first, then retained events in order.
		covered := map[uint64]int{}
		deliveredSeq := uint64(0)
		rec, gotGap, ok := s.peek()
		if !ok || gotGap == nil || rec.seq != 0 {
			rt.Fatalf("peek() = (%+v, %+v, %v), want gap first", rec, gotGap, ok)
		}
		for seq := gotGap.From(); seq <= gotGap.To(); seq++ {
			covered[seq]++
		}
		s.ackGap(gotGap.To())
		deliveredSeq = gotGap.To()
		for {
			rec, gotGap, ok := s.peek()
			if !ok {
				break
			}
			if gotGap != nil {
				rt.Fatalf("unexpected second gap %+v", gotGap)
			}
			covered[rec.seq]++
			s.ack(rec.seq)
			deliveredSeq = rec.seq
		}
		if s.delivered != uint64(total) || deliveredSeq != uint64(total) {
			rt.Fatalf("drained delivered = %d/%d, want %d", s.delivered, deliveredSeq, total)
		}
		if s.floor != uint64(drops) {
			rt.Fatalf("floor after drain = %d, want %d", s.floor, drops)
		}
		if len(s.pending) != 0 || s.gap != nil {
			rt.Fatalf("after drain pending=%d gap=%v, want empty", len(s.pending), s.gap)
		}
		// Every sequence 1..total is covered exactly once by the gap or retained deliveries.
		for seq := uint64(1); seq <= uint64(total); seq++ {
			if covered[seq] != 1 {
				rt.Fatalf("sequence %d covered %d times, want exactly once", seq, covered[seq])
			}
		}
	})
}

// rapidDelayedStore delays the first save after a subscription starts publishing, so concurrent
// publishers race a stale snapshot against newer writes unless persistence is serialized.
type rapidDelayedStore struct {
	mu      sync.Mutex
	states  map[string]Subscription
	delay   time.Duration
	delayed map[string]bool
}

func newRapidDelayedStore(delay time.Duration) *rapidDelayedStore {
	return &rapidDelayedStore{states: map[string]Subscription{}, delay: delay, delayed: map[string]bool{}}
}

func (s *rapidDelayedStore) Load(context.Context) ([]Subscription, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Subscription, 0, len(s.states))
	for _, st := range s.states {
		out = append(out, cloneSubscription(st))
	}
	return out, nil
}

func (s *rapidDelayedStore) Save(ctx context.Context, sub Subscription) error {
	s.mu.Lock()
	delay := time.Duration(0)
	if !s.delayed[sub.id] && sub.nextSeq >= 2 {
		s.delayed[sub.id] = true
		delay = s.delay
	}
	s.mu.Unlock()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.mu.Lock()
	s.states[sub.id] = cloneSubscription(sub)
	s.mu.Unlock()
	return nil
}

func (s *rapidDelayedStore) Delete(_ context.Context, id string) error {
	s.mu.Lock()
	delete(s.states, id)
	s.mu.Unlock()
	return nil
}

func (s *rapidDelayedStore) state(id string) (Subscription, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.states[id]
	return cloneSubscription(st), ok
}

// TestRapidEventBusConcurrentPublishPersistsLatestState checks EB-1 (Refs #40625): concurrent
// publishers racing a delayed earlier save must never leave an older snapshot in the store. While
// deliveries are blocked, the persisted state already holds every event; a restarted bus replays
// every event exactly once in per-publisher order.
func TestRapidEventBusConcurrentPublishPersistsLatestState(t *testing.T) {
	hostTopics := rapidEBHostTopics(t)
	topic := hostTopics[0]

	rapid.Check(t, func(rt *rapid.T) {
		nSubs := rapid.IntRange(1, 2).Draw(rt, "nSubs")
		nPubs := rapid.IntRange(2, 4).Draw(rt, "nPubs")
		perPub := rapid.IntRange(1, 4).Draw(rt, "perPub")
		delay := rapid.SampledFrom([]time.Duration{0, time.Millisecond, 2 * time.Millisecond}).Draw(rt, "delay")
		total := nPubs * perPub

		store := newRapidDelayedStore(delay)
		bus := New(store)
		release := make(chan struct{})
		ids := make([]string, 0, nSubs)
		for i := range nSubs {
			id := fmt.Sprintf("rapid/restart-%d", i)
			ids = append(ids, id)
			notify := func(ctx context.Context, event string, params map[string]any) error {
				select {
				case <-release:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			if err := bus.Subscribe(context.Background(), NewSubscriber(id, "rapid", []string{topic}, notify).WithDurable().WithQueue(total)); err != nil {
				rt.Fatalf("Subscribe(%s) error = %v", id, err)
			}
		}

		var wg sync.WaitGroup
		for p := range nPubs {
			wg.Add(1)
			go func(p int) {
				defer wg.Done()
				for i := range perPub {
					bus.Publish(topic, map[string]any{"tag": fmt.Sprintf("p%d-i%d", p, i), "p": p, "i": i})
				}
			}(p)
		}
		wg.Wait()

		for _, id := range ids {
			st, ok := store.state(id)
			if !ok {
				rt.Fatalf("%s state missing after concurrent publishes", id)
			}
			if st.nextSeq != uint64(total+1) {
				rt.Fatalf("%s persisted nextSeq = %d, want %d after concurrent publishes", id, st.nextSeq, total+1)
			}
			if st.delivered != 0 || len(st.pending) != total {
				rt.Fatalf("%s persisted delivered=%d pending=%d, want 0 %d", id, st.delivered, len(st.pending), total)
			}
			for j, rec := range st.pending {
				if rec.seq != uint64(j+1) {
					rt.Fatalf("%s persisted pending[%d].seq = %d, want %d", id, j, rec.seq, j+1)
				}
			}
		}
		bus.Close()

		for _, id := range ids {
			rec := &rapidEBRecorder{}
			restarted := New(store)
			if err := restarted.Subscribe(context.Background(), NewSubscriber(id, "rapid", []string{topic}, rec.notify).WithDurable().WithQueue(total)); err != nil {
				rt.Fatalf("restart Subscribe(%s) error = %v", id, err)
			}
			rapidEBWait(rt, "replay after restart "+id, func() bool { return rec.count() == total })
			restarted.Close()
			got := rec.snapshot()
			if len(got) != total {
				rt.Fatalf("%s replayed %d events, want %d", id, len(got), total)
			}
			seen := map[string]bool{}
			lastIndex := map[int]int{}
			for _, ev := range got {
				tag, _ := ev.params["tag"].(string)
				if seen[tag] {
					rt.Fatalf("%s replayed event %q twice", id, tag)
				}
				seen[tag] = true
				p, _ := ev.params["p"].(float64)
				idx, _ := ev.params["i"].(float64)
				if prev, has := lastIndex[int(p)]; has && int(idx) <= prev {
					rt.Fatalf("%s publisher %d order regressed: %d after %d", id, int(p), int(idx), prev)
				}
				lastIndex[int(p)] = int(idx)
			}
			if len(seen) != total {
				rt.Fatalf("%s replayed %d distinct events, want %d", id, len(seen), total)
			}
		}
	})
}

// TestRapidEventBusInFlightOverflowAck checks EB-3 (Refs #40625): overflow while an event is in
// flight drops only waiting events, never the in-flight head. The waiting queue stays bounded, the
// in-flight event is retained durably, and its later acknowledgement never produces a gap covering
// the already delivered sequence. Two phases cover overflow before and after an acknowledgement
// and further publishes; every sequence across both phases is covered exactly once.
func TestRapidEventBusInFlightOverflowAck(t *testing.T) {
	hostTopics := rapidEBHostTopics(t)
	topic := hostTopics[0]
	zeroPhaseHits, dropPhaseHits := 0, 0
	capOneHits, capMoreHits := 0, 0
	recordCase := func(capacity, drops1, drops2 int) {
		if capacity == 1 {
			capOneHits++
		} else {
			capMoreHits++
		}
		for _, drops := range []int{drops1, drops2} {
			if drops == 0 {
				zeroPhaseHits++
			} else {
				dropPhaseHits++
			}
		}
	}
	check := func(tb rapidEBFailer, capacity, drops1, drops2 int) {
		tb.Helper()
		total1 := capacity + drops1
		phase2First := total1 + 1
		total2 := phase2First + capacity + drops2 - 1

		store := NewMemoryStore()
		gate1, gate2 := make(chan struct{}), make(chan struct{})
		first1 := "e1"
		first2 := fmt.Sprintf("e%d", phase2First)
		gates := map[string]chan struct{}{first1: gate1, first2: gate2}
		started := make(chan string, 2)
		rec := &rapidEBRecorder{}
		notify := func(ctx context.Context, event string, params map[string]any) error {
			if event == "event."+topic {
				if tag, _ := params["tag"].(string); tag != "" {
					if gate, ok := gates[tag]; ok {
						started <- tag
						select {
						case <-gate:
						case <-ctx.Done():
							return ctx.Err()
						}
					}
				}
			}
			return rec.notify(ctx, event, params)
		}
		waitStarted := func(want string) {
			tb.Helper()
			select {
			case got := <-started:
				if got != want {
					tb.Fatalf("started delivery = %q, want %q", got, want)
				}
			case <-time.After(10 * time.Second):
				tb.Fatalf("delivery %s did not enter notify", want)
			}
		}
		bus := New(store)
		defer bus.Close()
		if err := bus.Subscribe(context.Background(), NewSubscriber("rapid/inflight", "rapid", []string{topic}, notify).WithDurable().WithQueue(capacity)); err != nil {
			tb.Fatalf("Subscribe() error = %v", err)
		}

		// Phase 1: e1 is in flight while the queue fills and overflows.
		bus.Publish(topic, map[string]any{"tag": first1})
		waitStarted(first1)
		for seq := 2; seq <= total1; seq++ {
			bus.Publish(topic, map[string]any{"tag": fmt.Sprintf("e%d", seq)})
		}
		delivered, pending, nextSeq, ok := rapidEBSubState(bus, "rapid/inflight")
		if !ok || delivered != 0 || nextSeq != uint64(total1+1) || pending != capacity-1 {
			tb.Fatalf("phase 1 in-flight state delivered=%d pending=%d nextSeq=%d ok=%v, want 0 %d %d true",
				delivered, pending, nextSeq, ok, capacity-1, total1+1)
		}
		floor1 := uint64(0)
		if drops1 > 0 {
			floor1 = uint64(1 + drops1)
		}
		st, ok := store.state("rapid/inflight")
		firstPersisted := uint64(0)
		if len(st.pending) > 0 {
			firstPersisted = st.pending[0].seq
		}
		if !ok || st.floor != floor1 || len(st.pending) != capacity || firstPersisted != 1 {
			tb.Fatalf("phase 1 persisted state = floor %d pending %d first %d ok=%v, want floor %d pending %d first 1 true",
				st.floor, len(st.pending), firstPersisted, ok, floor1, capacity)
		}
		close(gate1)
		rapidEBWait(tb, "phase 1 deliveries", func() bool {
			delivered, pending, nextSeq, ok := rapidEBSubState(bus, "rapid/inflight")
			return ok && delivered == uint64(total1) && pending == 0 && nextSeq == uint64(total1+1)
		})
		wantEvents1 := capacity
		if drops1 > 0 {
			wantEvents1++
		}
		rapidEBWait(tb, "phase 1 recorded deliveries", func() bool { return rec.count() == wantEvents1 })

		// Phase 2: after the earlier ack, the next event is in flight while the queue fills and overflows again.
		bus.Publish(topic, map[string]any{"tag": first2})
		waitStarted(first2)
		for seq := phase2First + 1; seq <= total2; seq++ {
			bus.Publish(topic, map[string]any{"tag": fmt.Sprintf("e%d", seq)})
		}
		delivered, pending, nextSeq, ok = rapidEBSubState(bus, "rapid/inflight")
		if !ok || delivered != uint64(total1) || nextSeq != uint64(total2+1) || pending != capacity-1 {
			tb.Fatalf("phase 2 in-flight state delivered=%d pending=%d nextSeq=%d ok=%v, want %d %d %d true",
				delivered, pending, nextSeq, ok, total1, capacity-1, total2+1)
		}
		floor2 := floor1
		if drops2 > 0 {
			floor2 = uint64(phase2First + drops2)
		}
		st, ok = store.state("rapid/inflight")
		firstPersisted = uint64(0)
		if len(st.pending) > 0 {
			firstPersisted = st.pending[0].seq
		}
		if !ok || st.floor != floor2 || len(st.pending) != capacity || firstPersisted != uint64(phase2First) {
			tb.Fatalf("phase 2 persisted state = floor %d pending %d first %d ok=%v, want floor %d pending %d first %d true",
				st.floor, len(st.pending), firstPersisted, ok, floor2, capacity, phase2First)
		}
		close(gate2)
		rapidEBWait(tb, "phase 2 deliveries", func() bool {
			delivered, pending, nextSeq, ok := rapidEBSubState(bus, "rapid/inflight")
			return ok && delivered == uint64(total2) && pending == 0 && nextSeq == uint64(total2+1)
		})
		wantEvents := wantEvents1 + capacity
		if drops2 > 0 {
			wantEvents++
		}
		rapidEBWait(tb, "phase 2 recorded deliveries", func() bool { return rec.count() == wantEvents })

		type gapRange struct{ from, to int }
		var wantGaps []gapRange
		if drops1 > 0 {
			wantGaps = append(wantGaps, gapRange{2, 1 + drops1})
		}
		if drops2 > 0 {
			wantGaps = append(wantGaps, gapRange{phase2First + 1, phase2First + drops2})
		}
		var wantTags []uint64
		wantTags = append(wantTags, 1)
		for seq := uint64(total1 - capacity + 2); seq <= uint64(total1); seq++ {
			wantTags = append(wantTags, seq)
		}
		wantTags = append(wantTags, uint64(phase2First))
		for seq := uint64(total2 - capacity + 2); seq <= uint64(total2); seq++ {
			wantTags = append(wantTags, seq)
		}

		got := rec.snapshot()
		if len(got) != wantEvents {
			tb.Fatalf("recorded events = %d, want %d", len(got), wantEvents)
		}
		var gotGaps []gapRange
		var gotTags []uint64
		covered := map[uint64]int{}
		for _, ev := range got {
			if ev.event == "event.gap" {
				from, _ := ev.params["from"].(int)
				to, _ := ev.params["to"].(int)
				if (from <= 1 && 1 <= to) || (from <= phase2First && phase2First <= to) {
					tb.Fatalf("gap %d..%d falsely covers an in-flight delivered sequence", from, to)
				}
				gotGaps = append(gotGaps, gapRange{from, to})
				for seq := uint64(from); seq <= uint64(to); seq++ {
					covered[seq]++
				}
				continue
			}
			tag, _ := ev.params["tag"].(string)
			var seq uint64
			if _, err := fmt.Sscanf(tag, "e%d", &seq); err != nil {
				tb.Fatalf("unexpected delivery tag %q", tag)
			}
			gotTags = append(gotTags, seq)
			covered[seq]++
		}
		if len(gotGaps) != len(wantGaps) {
			tb.Fatalf("gaps = %+v, want %+v", gotGaps, wantGaps)
		}
		for i := range wantGaps {
			if gotGaps[i] != wantGaps[i] {
				tb.Fatalf("gap %d = %+v, want %+v", i, gotGaps[i], wantGaps[i])
			}
		}
		if len(gotTags) != len(wantTags) {
			tb.Fatalf("delivered tags = %v, want %v", gotTags, wantTags)
		}
		for i := range wantTags {
			if gotTags[i] != wantTags[i] {
				tb.Fatalf("delivered tag %d = %d, want %d", i, gotTags[i], wantTags[i])
			}
		}
		for seq := uint64(1); seq <= uint64(total2); seq++ {
			if covered[seq] != 1 {
				tb.Fatalf("sequence %d covered %d times, want exactly once", seq, covered[seq])
			}
		}
	}

	// Deterministic witnesses guarantee every branch is exercised before
	// rapid.Check runs, so the hit guards cannot flake on generator output.
	for _, w := range []struct{ capacity, drops1, drops2 int }{
		{1, 0, 0}, // capacity one, zero-drop phases
		{1, 1, 1}, // capacity one, drop phases
		{2, 0, 0}, // capacity above one, zero-drop phases
		{2, 2, 0}, // capacity above one, first phase drops
		{4, 0, 3}, // capacity above one, second phase drops
	} {
		recordCase(w.capacity, w.drops1, w.drops2)
		check(t, w.capacity, w.drops1, w.drops2)
	}
	rapid.Check(t, func(rt *rapid.T) {
		capacity := rapid.IntRange(1, 4).Draw(rt, "capacity")
		drops1 := rapid.IntRange(0, 3).Draw(rt, "drops1")
		drops2 := rapid.IntRange(0, 3).Draw(rt, "drops2")
		recordCase(capacity, drops1, drops2)
		check(rt, capacity, drops1, drops2)
	})
	if zeroPhaseHits == 0 || dropPhaseHits == 0 || capOneHits == 0 || capMoreHits == 0 {
		t.Fatalf("generated cases missed a branch: zeroDropPhases=%d dropPhases=%d capacityOne=%d capacityMore=%d",
			zeroPhaseHits, dropPhaseHits, capOneHits, capMoreHits)
	}
}

// TestRapidEventBusSeededGapReplay checks the retained-offset gap contract: a stored delivered
// offset behind floor returns ErrGap, reports event.gap for exactly delivered+1..floor, then
// delivers retained pending events in sequence order and advances the persisted offset.
func TestRapidEventBusSeededGapReplay(t *testing.T) {
	hostTopics := rapidEBHostTopics(t)
	topic := hostTopics[0]

	rapid.Check(t, func(rt *rapid.T) {
		delivered := rapid.Uint64Range(0, 4).Draw(rt, "delivered")
		floorDelta := rapid.IntRange(0, 4).Draw(rt, "floorDelta")
		floor := delivered + uint64(floorDelta)
		pendingN := rapid.IntRange(0, 4).Draw(rt, "pendingN")
		nextSeq := floor + uint64(pendingN) + 1
		if pendingN == 0 {
			nextSeq = floor + 1
		}
		state := Subscription{
			id: "rapid/gap", extension: "rapid", topics: []string{topic}, durable: true,
			nextSeq: nextSeq, delivered: delivered, floor: floor,
		}
		for i := 0; i < pendingN; i++ {
			seq := floor + 1 + uint64(i)
			state.pending = append(state.pending, Record{
				seq: seq, topic: topic, payload: json.RawMessage(fmt.Sprintf(`{"tag":"p%d"}`, seq)), at: time.Unix(1, 0).UTC(),
			})
		}
		store := NewMemoryStore()
		if err := store.Save(context.Background(), state); err != nil {
			rt.Fatalf("Save() error = %v", err)
		}
		rec := &rapidEBRecorder{}
		bus := New(store)
		defer bus.Close()
		err := bus.Subscribe(context.Background(), NewSubscriber("rapid/gap", "rapid", []string{topic}, rec.notify).WithDurable())
		wantGap := floorDelta > 0
		if wantGap {
			if !errors.Is(err, ErrGap) {
				rt.Fatalf("Subscribe() error = %v, want ErrGap", err)
			}
			var gap *GapError
			if !errors.As(err, &gap) {
				rt.Fatalf("Subscribe() error %v does not unwrap to *GapError", err)
			}
			if gap.From() != delivered+1 || gap.To() != floor {
				rt.Fatalf("GapError = %d..%d, want %d..%d", gap.From(), gap.To(), delivered+1, floor)
			}
			if gap.Error() == "" || !strings.Contains(gap.Error(), fmt.Sprintf("%d..%d", delivered+1, floor)) {
				rt.Fatalf("GapError.Error() = %q, want the range", gap.Error())
			}
		} else if err != nil {
			rt.Fatalf("Subscribe() error = %v, want nil without a gap", err)
		}

		wantEvents := pendingN
		if wantGap {
			wantEvents++
		}
		rapidEBWait(rt, "replayed events", func() bool {
			return rec.count() == wantEvents
		})
		rapidEBWait(rt, "advanced offset", func() bool {
			st, ok := store.state("rapid/gap")
			return ok && st.delivered == uint64(nextSeq-1) && len(st.pending) == 0
		})
		events := rec.snapshot()
		if len(events) != wantEvents {
			rt.Fatalf("events = %d, want %d", len(events), wantEvents)
		}
		firstPending := 0
		if wantGap {
			gapView := events[0]
			if gapView.event != "event.gap" ||
				gapView.params["from"] != int(delivered+1) ||
				gapView.params["to"] != int(floor) {
				rt.Fatalf("first event = %+v, want event.gap %d..%d", gapView, delivered+1, floor)
			}
			firstPending = 1
		}
		for i := 0; i < pendingN; i++ {
			seq := floor + 1 + uint64(i)
			got := events[firstPending+i]
			if got.event != "event."+topic || got.params["tag"] != fmt.Sprintf("p%d", seq) {
				rt.Fatalf("retained event %d = %+v, want tag p%d", i, got, seq)
			}
		}
		st, _ := store.state("rapid/gap")
		if st.delivered != uint64(nextSeq-1) || st.nextSeq != nextSeq || st.floor != floor || len(st.pending) != 0 {
			rt.Fatalf("final state = delivered=%d floor=%d nextSeq=%d pending=%d, want %d %d %d 0",
				st.delivered, st.floor, st.nextSeq, len(st.pending), nextSeq-1, floor, nextSeq)
		}
	})
}

// TestRapidEventBusGenerationFence checks that changing a subscriber's process generation drops
// the events it was meant for without delivering them, while the delivery offset still advances.
func TestRapidEventBusGenerationFence(t *testing.T) {
	hostTopics := rapidEBHostTopics(t)
	topic := hostTopics[0]

	rapid.Check(t, func(rt *rapid.T) {
		initialGen := rapid.Uint64Range(0, 3).Draw(rt, "initialGen")
		if initialGen == 0 {
			initialGen = 1
		}
		nextGen := initialGen + rapid.Uint64Range(1, 3).Draw(rt, "generationDelta")
		before := rapid.IntRange(1, 3).Draw(rt, "before")
		after := rapid.IntRange(1, 3).Draw(rt, "after")

		var mu sync.Mutex
		gen := initialGen
		started := make(chan struct{}, 1)
		release := make(chan struct{})
		var delivered atomic.Int64
		rec := &rapidEBRecorder{}
		notify := func(ctx context.Context, event string, params map[string]any) error {
			delivered.Add(1)
			if delivered.Load() == 1 {
				started <- struct{}{}
				select {
				case <-release:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return rec.notify(ctx, event, params)
		}
		sub := NewSubscriber("rapid/gen", "rapid", []string{topic}, notify).
			WithDurable().
			WithQueue(64).
			WithGeneration(func() uint64 {
				mu.Lock()
				defer mu.Unlock()
				return gen
			})
		store := NewMemoryStore()
		bus := New(store)
		defer bus.Close()
		if err := bus.Subscribe(context.Background(), sub); err != nil {
			rt.Fatalf("Subscribe() error = %v", err)
		}

		for i := range before {
			bus.Publish(topic, map[string]any{"tag": fmt.Sprintf("b%d", i)})
		}
		<-started
		mu.Lock()
		gen = nextGen
		mu.Unlock()
		for i := range after {
			bus.Publish(topic, map[string]any{"tag": fmt.Sprintf("a%d", i)})
		}
		close(release)

		total := uint64(before + after)
		rapidEBWait(rt, "fenced offset", func() bool {
			st, ok := store.state("rapid/gen")
			return ok && st.delivered == total && len(st.pending) == 0
		})
		got := rec.snapshot()
		// The event in flight when the generation changed is the only one delivered.
		if len(got) != 1 || got[0].params["tag"] != "b0" {
			rt.Fatalf("delivered events = %+v, want only the in-flight b0", got)
		}
		rapidEBWait(rt, "no extra deliveries", func() bool { return rec.count() == 1 })
		st, _ := store.state("rapid/gen")
		if st.delivered != total || st.nextSeq != total+1 {
			rt.Fatalf("state delivered=%d nextSeq=%d, want %d %d", st.delivered, st.nextSeq, total, total+1)
		}
	})
}

// TestRapidEventBusGenerationZeroAndGuard checks the generation-zero rules and guard re-checks:
// a zero generation without activation drops events, and a revoked/default guard stops delivery
// while still advancing the offset so a restart never replays the refused event.
func TestRapidEventBusGenerationZeroAndGuard(t *testing.T) {
	hostTopics := rapidEBHostTopics(t)
	topic := hostTopics[0]

	rapid.Check(t, func(rt *rapid.T) {
		activate := rapid.Bool().Draw(rt, "activate")
		total := rapid.IntRange(1, 4).Draw(rt, "total")
		store := NewMemoryStore()
		// Activation flips active; notify refuses until active.
		var active atomic.Bool
		rec := &rapidEBRecorder{}
		notifyFn := func(ctx context.Context, event string, params map[string]any) error {
			if !active.Load() {
				return ErrNotRunning
			}
			return rec.notify(ctx, event, params)
		}
		sub := NewSubscriber("rapid/zero", "rapid", []string{topic}, notifyFn).
			WithDurable().
			WithQueue(64).
			WithGeneration(func() uint64 { return 0 })
		if activate {
			sub = sub.WithActivate(func(context.Context) error {
				active.Store(true)
				return nil
			})
		}
		bus := New(store)
		defer bus.Close()
		if err := bus.Subscribe(context.Background(), sub); err != nil {
			rt.Fatalf("Subscribe() error = %v", err)
		}
		deliveredCount := 0
		for i := range total {
			bus.Publish(topic, map[string]any{"tag": fmt.Sprintf("e%d", i)})
			deliveredCount++
			rapidEBWait(rt, "generation-zero offset", func() bool {
				delivered, pending, _, ok := rapidEBSubState(bus, "rapid/zero")
				if !ok || delivered != uint64(deliveredCount) || pending != 0 {
					return false
				}
				return !activate || rec.count() >= deliveredCount
			})
		}
		got := rec.snapshot()
		if activate {
			if len(got) != total {
				rt.Fatalf("activated deliveries = %d, want %d", len(got), total)
			}
		} else if len(got) != 0 {
			rt.Fatalf("zero generation without activation delivered %+v, want none", got)
		}
	})

	// Guard re-check: allowed -> revoked/default error -> allowed again. Dropped events stay out.
	rapid.Check(t, func(rt *rapid.T) {
		var guardErr atomic.Value
		guardErr.Store("")
		mode := rapid.SampledFrom([]string{"revoked", "stale", "other", ""}).Draw(rt, "guardMode")
		rec := &rapidEBRecorder{}
		sub := NewSubscriber("rapid/guard", "rapid", []string{topic}, rec.notify).
			WithDurable().
			WithQueue(64).
			WithGuard(func(string) error {
				switch guardErr.Load().(string) {
				case "revoked":
					return ErrRevoked
				case "stale":
					return ErrStaleGeneration
				case "other":
					return errors.New("rapid: custom guard denial")
				}
				return nil
			})
		store := NewMemoryStore()
		bus := New(store)
		defer bus.Close()
		if err := bus.Subscribe(context.Background(), sub); err != nil {
			rt.Fatalf("Subscribe() error = %v", err)
		}
		bus.Publish(topic, map[string]any{"tag": "ok1"})
		rapidEBWait(rt, "allowed delivery", func() bool {
			delivered, pending, _, ok := rapidEBSubState(bus, "rapid/guard")
			return ok && delivered == 1 && pending == 0
		})
		if mode != "" {
			guardErr.Store(mode)
		}
		bus.Publish(topic, map[string]any{"tag": "blocked"})
		rapidEBWait(rt, "blocked offset", func() bool {
			delivered, pending, _, ok := rapidEBSubState(bus, "rapid/guard")
			return ok && delivered == 2 && pending == 0
		})
		guardErr.Store("")
		bus.Publish(topic, map[string]any{"tag": "ok2"})
		rapidEBWait(rt, "second allowed offset", func() bool {
			delivered, pending, _, ok := rapidEBSubState(bus, "rapid/guard")
			return ok && delivered == 3 && pending == 0
		})
		got := rec.snapshot()
		wantTags := []string{"ok1", "ok2"}
		if mode == "" {
			wantTags = []string{"ok1", "blocked", "ok2"}
		}
		if len(got) != len(wantTags) {
			rt.Fatalf("guard mode %q delivered %d events (%+v), want %v", mode, len(got), got, wantTags)
		}
		for i, tag := range wantTags {
			if got[i].params["tag"] != tag {
				rt.Fatalf("guard mode %q delivery %d = %+v, want %s", mode, i, got[i], tag)
			}
		}
	})
}

// TestRapidEventBusActivateOutcomes checks the activate path: a refusal that is revoked or stale
// drops the event (offset advances), while a successful activation retries the notify call.
func TestRapidEventBusActivateOutcomes(t *testing.T) {
	hostTopics := rapidEBHostTopics(t)
	topic := hostTopics[0]

	rapid.Check(t, func(rt *rapid.T) {
		activateOutcome := rapid.SampledFrom([]string{"ok", "revoked", "stale"}).Draw(rt, "activateOutcome")
		total := rapid.IntRange(1, 3).Draw(rt, "total")
		var active atomic.Bool
		rec := &rapidEBRecorder{}
		var activates atomic.Int64
		sub := NewSubscriber("rapid/activate", "rapid", []string{topic}, func(ctx context.Context, event string, params map[string]any) error {
			if !active.Load() {
				return ErrNotRunning
			}
			return rec.notify(ctx, event, params)
		}).WithDurable().WithQueue(64).WithActivate(func(context.Context) error {
			activates.Add(1)
			switch activateOutcome {
			case "revoked":
				return ErrRevoked
			case "stale":
				return ErrStaleGeneration
			default:
				active.Store(true)
				return nil
			}
		})
		store := NewMemoryStore()
		bus := New(store)
		defer bus.Close()
		if err := bus.Subscribe(context.Background(), sub); err != nil {
			rt.Fatalf("Subscribe() error = %v", err)
		}
		deliveredCount := 0
		for i := range total {
			bus.Publish(topic, map[string]any{"tag": fmt.Sprintf("e%d", i)})
			deliveredCount++
			wantRecorded := 0
			if activateOutcome == "ok" {
				wantRecorded = deliveredCount
			}
			rapidEBWait(rt, "activate offset", func() bool {
				delivered, pending, _, ok := rapidEBSubState(bus, "rapid/activate")
				return ok && delivered == uint64(deliveredCount) && pending == 0 && rec.count() >= wantRecorded
			})
		}
		got := rec.snapshot()
		if activateOutcome == "ok" {
			if len(got) != total || activates.Load() == 0 {
				rt.Fatalf("delivered = %d, activates = %d, want %d deliveries and at least one activation", len(got), activates.Load(), total)
			}
		} else if len(got) != 0 {
			rt.Fatalf("activation %s delivered %+v, want none", activateOutcome, got)
		}
	})
}

// TestRapidEventBusConcurrentSubscribers publishes from several goroutines into several durable
// subscribers at once. Under -race every event reaches each matching subscriber exactly once and
// per-publisher order is preserved; capacities exceed the total event count so no gap arises.
func TestRapidEventBusConcurrentSubscribers(t *testing.T) {
	allTopics := rapidEBHostTopics(t)
	pool := append([]string(nil), allTopics[:min(2, len(allTopics))]...)

	rapid.Check(t, func(rt *rapid.T) {
		nSubs := rapid.IntRange(1, 3).Draw(rt, "nSubs")
		nPubs := rapid.IntRange(2, 4).Draw(rt, "nPubs")
		perPub := rapid.IntRange(1, 4).Draw(rt, "perPub")
		total := nPubs * perPub

		type subSpec struct {
			id     string
			topics []string
			rec    *rapidEBRecorder
		}
		store := NewMemoryStore()
		bus := New(store)
		defer bus.Close()
		var subs []subSpec
		for i := range nSubs {
			// Every subscriber includes pool[0]; the first event always uses pool[0], so every
			// subscriber has at least one matching delivery in each generated case.
			topics := []string{pool[0]}
			for j, extra := range pool[1:] {
				if rapid.Bool().Draw(rt, fmt.Sprintf("sub%dExtraTopic%d", i, j)) {
					topics = append(topics, extra)
				}
			}
			rec := &rapidEBRecorder{}
			id := fmt.Sprintf("rapid/concurrent-%d", i)
			if err := bus.Subscribe(context.Background(), NewSubscriber(id, "rapid", topics, rec.notify).WithDurable().WithQueue(total+4)); err != nil {
				rt.Fatalf("Subscribe(%s) error = %v", id, err)
			}
			subs = append(subs, subSpec{id: id, topics: topics, rec: rec})
		}

		type eventSpec struct {
			publisher int
			index     int
			topic     string
			tag       string
		}
		events := make([][]eventSpec, nPubs)
		for p := range nPubs {
			for i := range perPub {
				topic := pool[0]
				if p != 0 || i != 0 {
					topic = pool[rapid.IntRange(0, len(pool)-1).Draw(rt, fmt.Sprintf("topic_p%d_i%d", p, i))]
				}
				events[p] = append(events[p], eventSpec{publisher: p, index: i, topic: topic, tag: fmt.Sprintf("p%d-i%d", p, i)})
			}
		}

		var wg sync.WaitGroup
		for p := range nPubs {
			wg.Add(1)
			go func(p int) {
				defer wg.Done()
				for _, ev := range events[p] {
					bus.Publish(ev.topic, map[string]any{"tag": ev.tag, "p": ev.publisher, "i": ev.index})
				}
			}(p)
		}
		wg.Wait()

		for _, sub := range subs {
			want := map[string]bool{}
			wantCount := 0
			for p := range nPubs {
				for _, ev := range events[p] {
					for _, topic := range sub.topics {
						if topic == ev.topic {
							want[ev.tag] = true
							wantCount++
							break
						}
					}
				}
			}
			if wantCount == 0 {
				rt.Fatalf("%s has no matching event in generated case", sub.id)
			}
			rapidEBWait(rt, "concurrent deliveries "+sub.id, func() bool {
				return sub.rec.count() == wantCount
			})
			got := sub.rec.snapshot()
			if len(got) != wantCount {
				rt.Fatalf("%s delivered %d events, want %d", sub.id, len(got), wantCount)
			}
			seen := map[string]bool{}
			lastIndex := map[int]int{}
			for _, ev := range got {
				tag, _ := ev.params["tag"].(string)
				if !want[tag] {
					rt.Fatalf("%s received unexpected event %q", sub.id, tag)
				}
				if seen[tag] {
					rt.Fatalf("%s received event %q twice", sub.id, tag)
				}
				seen[tag] = true
				p, _ := ev.params["p"].(float64)
				idx, _ := ev.params["i"].(float64)
				prev, has := lastIndex[int(p)]
				if has && int(idx) <= prev {
					rt.Fatalf("%s publisher %d order regressed: %d after %d", sub.id, int(p), int(idx), prev)
				}
				lastIndex[int(p)] = int(idx)
			}
			if len(seen) != wantCount {
				rt.Fatalf("%s saw %d distinct events, want %d", sub.id, len(seen), wantCount)
			}
		}
	})
}

// TestRapidEventBusTopicsAndPolicies checks the sorted host topic catalog and that every host
// topic has a stable scope list copy.
func TestRapidEventBusTopicsAndPolicies(t *testing.T) {
	topics := HostTopics()
	if !sort.StringsAreSorted(topics) {
		t.Fatalf("HostTopics() is not sorted: %v", topics)
	}
	seen := map[string]bool{}
	for _, topic := range topics {
		if !IsHostTopic(topic) || seen[topic] {
			t.Fatalf("HostTopics() entry %q is duplicate or not a host topic", topic)
		}
		seen[topic] = true
		scopes := HostTopicScopes(topic)
		if len(scopes) > 0 {
			scopes[0] = "rapid.mutated"
			if again := HostTopicScopes(topic); len(again) > 0 && again[0] == "rapid.mutated" {
				t.Fatalf("HostTopicScopes(%q) exposed its backing slice", topic)
			}
		}
	}
	if IsHostTopic("") || IsHostTopic("rapid.not-a-host-topic") {
		t.Fatal("IsHostTopic accepted an unknown topic")
	}
}

// TestRapidEventBusValidationWhitespaceID covers the whitespace rule in subscriber validation
// with otherwise valid configuration.
func TestRapidEventBusValidationWhitespaceID(t *testing.T) {
	hostTopics := rapidEBHostTopics(t)
	topic := hostTopics[0]
	rapid.Check(t, func(rt *rapid.T) {
		id := rapid.SampledFrom([]string{"x y", "tab\tid", "line\nid", "carriage\rid"}).Draw(rt, "id")
		ext := rapid.SampledFrom([]string{"ex", "ext"}).Draw(rt, "ext")
		store := NewMemoryStore()
		bus := New(store)
		defer bus.Close()
		cfg := NewSubscriber(id, ext, []string{topic}, func(context.Context, string, map[string]any) error { return nil }).WithDurable()
		if err := bus.Subscribe(context.Background(), cfg); !errors.Is(err, ErrInvalidSubscription) {
			rt.Fatalf("Subscribe(%q) error = %v, want ErrInvalidSubscription", id, err)
		}
		if got := bus.DurableSubscriptions(); got != 0 {
			rt.Fatalf("DurableSubscriptions() = %d after invalid subscribe, want 0", got)
		}
		if writes := store.writeCount(); writes != 0 {
			rt.Fatalf("invalid subscribe wrote %d times", writes)
		}
	})
}

// TestRapidEventBusCloseDuringNotifyFailure checks that closing the bus cancels a worker whose
// delivery is failing and does not hang Close.
func TestRapidEventBusCloseDuringNotifyFailure(t *testing.T) {
	hostTopics := rapidEBHostTopics(t)
	topic := hostTopics[0]
	rapid.Check(t, func(rt *rapid.T) {
		store := NewMemoryStore()
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		notify := func(ctx context.Context, _ string, _ map[string]any) error {
			select {
			case entered <- struct{}{}:
			default:
			}
			select {
			case <-release:
				return errors.New("rapid: permanent notify failure")
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		bus := New(store)
		if err := bus.Subscribe(context.Background(), NewSubscriber("rapid/close", "rapid", []string{topic}, notify).WithDurable().WithQueue(4)); err != nil {
			rt.Fatalf("Subscribe error = %v", err)
		}
		bus.Publish(topic, map[string]any{"tag": "x"})
		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			rt.Fatal("notify was not called")
		}
		closed := make(chan struct{})
		go func() {
			bus.Close()
			close(closed)
		}()
		rapidEBWait(rt, "bus cancellation", func() bool { return bus.ctx.Err() != nil })
		close(release)
		select {
		case <-closed:
		case <-time.After(10 * time.Second):
			rt.Fatal("bus.Close hung during failing delivery")
		}
	})
}

// rapidEBPublished is one host event published while a subscription starts.
type rapidEBPublished struct {
	topic string
	tag   string
}

// rapidEBStartupSchedule is one generated startup interleaving: a subscription
// starts behind a gated Store.Load and initial Store.Save while bursts of
// matching and non-matching events publish, and the store or bus may fail,
// cancel or close at either gate.
type rapidEBStartupSchedule struct {
	capacity    int
	subTopics   []string
	restored    bool
	delivered   uint64
	floor       uint64
	head        bool
	tailCount   int
	burst1      []rapidEBPublished
	loadOutcome string
	burst2      []rapidEBPublished
	saveOutcome string
	postCommit  []rapidEBPublished
}

// rapidEBRestoredState builds a persisted subscription state seeded in the
// store before startup, including optional in-flight head and tail events.
func rapidEBRestoredState(id, ext string, subTopics []string, delivered, floor uint64, head bool, tailCount int) Subscription {
	topic := subTopics[0]
	state := Subscription{
		id: id, extension: ext, topics: append([]string(nil), subTopics...), durable: true,
		nextSeq: floor + uint64(tailCount) + 1, delivered: delivered, floor: floor,
	}
	if head {
		seq := delivered + 1
		state.pending = append(state.pending, Record{
			seq: seq, topic: topic, payload: json.RawMessage(fmt.Sprintf(`{"tag":"r%d"}`, seq)), at: time.Unix(int64(seq), 0).UTC(),
		})
	}
	for i := 1; i <= tailCount; i++ {
		seq := floor + uint64(i)
		state.pending = append(state.pending, Record{
			seq: seq, topic: topic, payload: json.RawMessage(fmt.Sprintf(`{"tag":"r%d"}`, seq)), at: time.Unix(int64(seq), 0).UTC(),
		})
	}
	return state
}

// restoredState builds the persisted state seeded in the store before startup.
func (sch rapidEBStartupSchedule) restoredState() Subscription {
	return rapidEBRestoredState("rapid/startup", "rapid", sch.subTopics, sch.delivered, sch.floor, sch.head, sch.tailCount)
}

// rapidEBCommitSchedule is one generated commit-window interleaving: the
// post-drain Save is gated while events publish, and the Save either succeeds
// or fails after aborting the starting subscription.
type rapidEBCommitSchedule struct {
	capacity    int
	subTopics   []string
	restored    bool
	delivered   uint64
	floor       uint64
	head        bool
	tailCount   int
	burst1      []rapidEBPublished
	burst2      []rapidEBPublished
	saveOutcome string
	commitWin   []rapidEBPublished
}

func (sch rapidEBCommitSchedule) restoredState() Subscription {
	return rapidEBRestoredState("rapid/startup", "rapid", sch.subTopics, sch.delivered, sch.floor, sch.head, sch.tailCount)
}

// rapidEBChanRecorder records deliveries and signals each one on ch so tests
// wait for exact counts without polling.
type rapidEBChanRecorder struct {
	mu     sync.Mutex
	events []rapidEBEvent
	ch     chan struct{}
}

func (r *rapidEBChanRecorder) notify(_ context.Context, event string, params map[string]any) error {
	cp := make(map[string]any, len(params))
	for k, v := range params {
		cp[k] = v
	}
	r.mu.Lock()
	r.events = append(r.events, rapidEBEvent{event: event, params: cp})
	r.mu.Unlock()
	r.ch <- struct{}{}
	return nil
}

func (r *rapidEBChanRecorder) snapshot() []rapidEBEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]rapidEBEvent(nil), r.events...)
}

func (r *rapidEBChanRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.events)
}

func rapidEBWaitCount(tb rapidEBFailer, rec *rapidEBChanRecorder, want int) {
	tb.Helper()
	deadline := time.After(10 * time.Second)
	for rec.count() < want {
		select {
		case <-rec.ch:
		case <-deadline:
			tb.Fatalf("timed out waiting for %d deliveries, got %d", want, rec.count())
		}
	}
}

// rapidEBFullState reads the in-memory subscription state under its lock.
type rapidEBFullState struct {
	delivered uint64
	pending   int
	nextSeq   uint64
	floor     uint64
	inflight  bool
	gap       *GapError
	ok        bool
}

func rapidEBSubFullState(bus *Bus, id string) rapidEBFullState {
	bus.mu.Lock()
	s := bus.subs[id]
	bus.mu.Unlock()
	if s == nil {
		return rapidEBFullState{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return rapidEBFullState{
		delivered: s.delivered, pending: len(s.pending), nextSeq: s.nextSeq, floor: s.floor,
		inflight: s.inflight != nil, gap: s.gap.clone(), ok: true,
	}
}

// rapidEBModelEvent is one event in the independent reference model.
type rapidEBModelEvent struct {
	seq   uint64
	topic string
	tag   string
}

// rapidEBModelGap is the model's unreported dropped range.
type rapidEBModelGap struct {
	from, to uint64
	topics   []string
}

// rapidEBModel is an independent reference model of the durable subscription's
// bounded queue and gap bookkeeping during startup and delivery. It derives
// the retained suffix and dropped prefix declaratively from the combined
// sequence stream instead of replaying the production incremental bookkeeping.
type rapidEBModel struct {
	capacity  int
	nextSeq   uint64
	delivered uint64
	floor     uint64
	pending   []rapidEBModelEvent
	gap       *rapidEBModelGap
}

// rapidEBWant is one expected delivery: either a gap signal or an event.
type rapidEBWant struct {
	gap        bool
	from, to   uint64
	topics     []string
	topic, tag string
	seq        uint64
}

func rapidEBModelMatches(ev rapidEBPublished, subTopics []string) bool {
	if !IsHostTopic(ev.topic) {
		return false
	}
	for _, topic := range subTopics {
		if topic == ev.topic {
			return true
		}
	}
	return false
}

func rapidEBAddTopic(topics *[]string, topic string) {
	if topic == "" {
		return
	}
	for _, existing := range *topics {
		if existing == topic {
			return
		}
	}
	*topics = append(*topics, topic)
}

func rapidEBModelFromSchedule(sch rapidEBStartupSchedule) *rapidEBModel {
	return rapidEBModelFromStream(sch.capacity, sch.subTopics, sch.restored, sch.delivered, sch.floor, sch.head, sch.tailCount, sch.burst1, sch.burst2)
}

// rapidEBModelFromStream builds the reference model from the restored state and
// the ordered streams of published events.
func rapidEBModelFromStream(capacity int, subTopics []string, restored bool, delivered, floor uint64, head bool, tailCount int, streams ...[]rapidEBPublished) *rapidEBModel {
	m := &rapidEBModel{capacity: capacity, nextSeq: 1}
	var combined []rapidEBModelEvent
	if restored {
		topic := subTopics[0]
		m.delivered = delivered
		m.floor = floor
		m.nextSeq = floor + uint64(tailCount) + 1
		if head {
			seq := delivered + 1
			combined = append(combined, rapidEBModelEvent{seq: seq, topic: topic, tag: fmt.Sprintf("r%d", seq)})
		}
		for i := 1; i <= tailCount; i++ {
			seq := floor + uint64(i)
			combined = append(combined, rapidEBModelEvent{seq: seq, topic: topic, tag: fmt.Sprintf("r%d", seq)})
		}
	}
	for _, stream := range streams {
		for _, ev := range stream {
			if !rapidEBModelMatches(ev, subTopics) {
				continue
			}
			combined = append(combined, rapidEBModelEvent{seq: m.nextSeq, topic: ev.topic, tag: ev.tag})
			m.nextSeq++
		}
	}
	keep := min(m.capacity, len(combined))
	dropped := combined[:len(combined)-keep]
	m.pending = append([]rapidEBModelEvent(nil), combined[len(combined)-keep:]...)
	for _, ev := range dropped {
		if ev.seq > m.floor {
			m.floor = ev.seq
		}
	}
	if m.delivered < m.floor {
		inPending := map[uint64]bool{}
		for _, ev := range m.pending {
			inPending[ev.seq] = true
		}
		var from, to uint64
		count := 0
		for seq := m.delivered + 1; seq <= m.floor; seq++ {
			if inPending[seq] {
				continue
			}
			if count == 0 {
				from = seq
			}
			to = seq
			count++
		}
		if count > 0 {
			m.gap = &rapidEBModelGap{from: from, to: to}
			for _, ev := range dropped {
				if ev.seq >= from && ev.seq <= to {
					rapidEBAddTopic(&m.gap.topics, ev.topic)
				}
			}
		}
	}
	return m
}

func (m *rapidEBModel) gapBeforeDelivery() *rapidEBModelGap {
	if m.gap == nil {
		return nil
	}
	return &rapidEBModelGap{from: m.gap.from, to: m.gap.to, topics: append([]string(nil), m.gap.topics...)}
}

// drainDeliveries simulates the delivery worker draining the gap and pending
// queue in order, updating the model to the acknowledged state.
func (m *rapidEBModel) drainDeliveries() []rapidEBWant {
	var out []rapidEBWant
	pending := append([]rapidEBModelEvent(nil), m.pending...)
	gap := m.gapBeforeDelivery()
	for len(pending) > 0 || gap != nil {
		if gap != nil && (len(pending) == 0 || pending[0].seq > gap.from) {
			out = append(out, rapidEBWant{gap: true, from: gap.from, to: gap.to, topics: append([]string(nil), gap.topics...)})
			if gap.to > m.delivered {
				m.delivered = gap.to
			}
			if gap.to > m.floor {
				m.floor = gap.to
			}
			gap = nil
			continue
		}
		ev := pending[0]
		pending = pending[1:]
		out = append(out, rapidEBWant{topic: ev.topic, tag: ev.tag, seq: ev.seq})
		if ev.seq > m.delivered {
			m.delivered = ev.seq
		}
	}
	m.pending = nil
	m.gap = nil
	return out
}

// deliverPublished records one post-commit event that is delivered and
// acknowledged before the next publish, and returns its expected delivery and
// sequence.
func (m *rapidEBModel) deliverPublished(topic, tag string) (rapidEBWant, uint64) {
	seq := m.nextSeq
	m.nextSeq++
	if seq > m.delivered {
		m.delivered = seq
	}
	return rapidEBWant{topic: topic, tag: tag, seq: seq}, seq
}

func rapidEBSortedStrings(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}

func rapidEBCompareDelivery(tb rapidEBFailer, idx int, got rapidEBEvent, want rapidEBWant) {
	tb.Helper()
	if want.gap {
		if got.event != "event.gap" {
			tb.Fatalf("delivery %d = %+v, want event.gap %d..%d", idx, got, want.from, want.to)
		}
		if got.params["from"] != int(want.from) || got.params["to"] != int(want.to) {
			tb.Fatalf("delivery %d gap = %v, want %d..%d", idx, got.params, want.from, want.to)
		}
		rawTopics, has := got.params["topics"]
		var gotTopics []string
		if has {
			gotTopics, _ = rawTopics.([]string)
		}
		if !reflect.DeepEqual(rapidEBSortedStrings(gotTopics), rapidEBSortedStrings(want.topics)) {
			tb.Fatalf("delivery %d gap topics = %v, want %v", idx, gotTopics, want.topics)
		}
		return
	}
	if got.event != "event."+want.topic || got.params["tag"] != want.tag {
		tb.Fatalf("delivery %d = %+v, want event.%s tag %s", idx, got, want.topic, want.tag)
	}
}

func rapidEBAwaitSignal(tb rapidEBFailer, what string, ch <-chan struct{}) {
	tb.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		tb.Fatalf("timed out waiting for %s", what)
	}
}

func rapidEBAwaitErr(tb rapidEBFailer, what string, ch <-chan error) error {
	tb.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(5 * time.Second):
		tb.Fatalf("timed out waiting for %s", what)
		return nil
	}
}

func rapidEBAssertStartupCleaned(tb rapidEBFailer, bus *Bus, st *startingSub, id string) {
	tb.Helper()
	st.mu.Lock()
	failed, done, buffered, dropped, topics := st.failed, st.done, len(st.buffered), st.dropped, len(st.topics)
	st.mu.Unlock()
	if !failed || done {
		tb.Fatalf("starting state failed=%v done=%v, want failed true done false", failed, done)
	}
	if buffered != 0 || dropped != 0 || topics != 0 {
		tb.Fatalf("starting buffer retained %d buffered, %d dropped, %d topics after failure", buffered, dropped, topics)
	}
	bus.mu.Lock()
	entry := bus.starting[id]
	starting := len(bus.starting)
	bus.mu.Unlock()
	if entry != nil || starting != 0 {
		tb.Fatalf("starting entries = %d (entry present=%v), want 0", starting, entry != nil)
	}
	if got := bus.DurableSubscriptions(); got != 0 {
		tb.Fatalf("DurableSubscriptions() = %d, want 0", got)
	}
}

func rapidEBRecordTag(tb rapidEBFailer, rec Record) string {
	tb.Helper()
	var payload map[string]any
	if err := json.Unmarshal(rec.payload, &payload); err != nil {
		tb.Fatalf("record payload %s: %v", rec.payload, err)
	}
	tag, _ := payload["tag"].(string)
	return tag
}

// validateRapidEBModel fails closed when the reference model's retained queue
// is unbounded, its dropped sequences are not one contiguous range, or its gap
// range overlaps retained events.
func validateRapidEBModel(tb rapidEBFailer, m *rapidEBModel) {
	tb.Helper()
	if len(m.pending) > m.capacity {
		tb.Fatalf("model pending len = %d, want <= capacity %d", len(m.pending), m.capacity)
	}
	inPending := map[uint64]bool{}
	for i, ev := range m.pending {
		if i > 0 && ev.seq <= m.pending[i-1].seq {
			tb.Fatalf("model pending seq not increasing: %d after %d", ev.seq, m.pending[i-1].seq)
		}
		inPending[ev.seq] = true
	}
	missing := 0
	var firstMissing, lastMissing uint64
	for seq := m.delivered + 1; seq <= m.floor; seq++ {
		if inPending[seq] {
			continue
		}
		if missing == 0 {
			firstMissing = seq
		}
		lastMissing = seq
		missing++
	}
	if m.gap == nil {
		if missing != 0 {
			tb.Fatalf("model has %d missing sequences in %d..%d but no gap", missing, m.delivered+1, m.floor)
		}
		return
	}
	if m.gap.from > m.gap.to {
		tb.Fatalf("model gap = %d..%d, want from <= to", m.gap.from, m.gap.to)
	}
	if m.gap.from <= m.delivered {
		tb.Fatalf("model gap starts at %d, want > delivered %d", m.gap.from, m.delivered)
	}
	if m.gap.to > m.floor {
		tb.Fatalf("model gap ends at %d, want <= floor %d", m.gap.to, m.floor)
	}
	if missing != int(m.gap.to-m.gap.from+1) {
		tb.Fatalf("model missing sequence count = %d, gap %d..%d covers %d, want contiguous dropped range",
			missing, m.gap.from, m.gap.to, m.gap.to-m.gap.from+1)
	}
	if m.gap.from != firstMissing || m.gap.to != lastMissing {
		tb.Fatalf("model gap = %d..%d, want first missing %d..last missing %d", m.gap.from, m.gap.to, firstMissing, lastMissing)
	}
	for _, ev := range m.pending {
		if ev.seq >= m.gap.from && ev.seq <= m.gap.to {
			tb.Fatalf("model pending seq %d overlaps gap %d..%d", ev.seq, m.gap.from, m.gap.to)
		}
	}
}

// rapidEBValidateWants fails closed when expected event deliveries are out of
// order or fall inside an expected gap range.
func rapidEBValidateWants(tb rapidEBFailer, wants []rapidEBWant) {
	tb.Helper()
	type seqRange struct{ from, to uint64 }
	var gaps []seqRange
	for _, w := range wants {
		if !w.gap {
			continue
		}
		if w.from > w.to {
			tb.Fatalf("expected gap %d..%d has from > to", w.from, w.to)
		}
		gaps = append(gaps, seqRange{w.from, w.to})
	}
	var lastSeq uint64
	for i, w := range wants {
		if w.gap {
			continue
		}
		if w.seq == 0 {
			tb.Fatalf("delivery %d event %s has zero seq", i, w.tag)
		}
		if w.seq <= lastSeq {
			tb.Fatalf("delivery %d event seq %d not strictly increasing after %d", i, w.seq, lastSeq)
		}
		lastSeq = w.seq
		for _, g := range gaps {
			if w.seq >= g.from && w.seq <= g.to {
				tb.Fatalf("delivery %d event seq %d overlaps gap %d..%d", i, w.seq, g.from, g.to)
			}
		}
	}
}

// rapidEBCloneForRestore rebuilds the model state a restarted subscription
// sees from persisted state: the gap range is derived again without topics.
func rapidEBCloneForRestore(m *rapidEBModel) *rapidEBModel {
	out := &rapidEBModel{
		capacity: m.capacity, nextSeq: m.nextSeq, delivered: m.delivered, floor: m.floor,
		pending: append([]rapidEBModelEvent(nil), m.pending...),
	}
	if m.gap != nil {
		out.gap = &rapidEBModelGap{from: m.gap.from, to: m.gap.to}
	}
	return out
}

func rapidEBAssertPersistedModel(tb rapidEBFailer, store *startupGateStore, id string, model *rapidEBModel) {
	tb.Helper()
	state, ok := store.state(id)
	if !ok {
		tb.Fatalf("persisted state for %s missing", id)
	}
	if state.delivered != model.delivered || state.nextSeq != model.nextSeq || state.floor != model.floor {
		tb.Fatalf("persisted state delivered=%d nextSeq=%d floor=%d, want %d %d %d",
			state.delivered, state.nextSeq, state.floor, model.delivered, model.nextSeq, model.floor)
	}
	if len(state.pending) != len(model.pending) {
		tb.Fatalf("persisted pending len = %d, want %d", len(state.pending), len(model.pending))
	}
	for i, want := range model.pending {
		if state.pending[i].seq != want.seq || rapidEBRecordTag(tb, state.pending[i]) != want.tag {
			tb.Fatalf("persisted pending[%d] = seq %d tag %q, want seq %d tag %q",
				i, state.pending[i].seq, rapidEBRecordTag(tb, state.pending[i]), want.seq, want.tag)
		}
	}
}

func rapidEBAssertCommitFailed(tb rapidEBFailer, bus *Bus, st *startingSub, id string, rec *rapidEBChanRecorder) {
	tb.Helper()
	st.mu.Lock()
	failed, done, buffered, dropped, topics := st.failed, st.done, len(st.buffered), st.dropped, len(st.topics)
	st.mu.Unlock()
	if !failed || !done {
		tb.Fatalf("starting state failed=%v done=%v, want true true", failed, done)
	}
	if buffered != 0 || dropped != 0 || topics != 0 {
		tb.Fatalf("starting buffer retained %d buffered, %d dropped, %d topics after failure", buffered, dropped, topics)
	}
	bus.mu.Lock()
	entry := bus.starting[id]
	starting := len(bus.starting)
	bus.mu.Unlock()
	if entry != nil || starting != 0 {
		tb.Fatalf("starting entries = %d (entry present=%v), want 0", starting, entry != nil)
	}
	if got := bus.DurableSubscriptions(); got != 0 {
		tb.Fatalf("DurableSubscriptions() = %d, want 0", got)
	}
	if got := rec.count(); got != 0 {
		tb.Fatalf("deliveries after failed start = %d, want 0", got)
	}
}

func rapidEBDrawTopics(rt *rapid.T, hostTopics []string) (subTopics, nonMatch []string) {
	first := hostTopics[rapid.IntRange(0, len(hostTopics)-1).Draw(rt, "subTopic0")]
	subTopics = []string{first}
	if rapid.Bool().Draw(rt, "secondSubTopic") {
		second := hostTopics[rapid.IntRange(0, len(hostTopics)-1).Draw(rt, "subTopic1")]
		if second != first {
			subTopics = append(subTopics, second)
		}
	}
	for _, topic := range hostTopics {
		if topic == subTopics[0] || (len(subTopics) > 1 && topic == subTopics[1]) {
			continue
		}
		nonMatch = append(nonMatch, topic)
	}
	return subTopics, nonMatch
}

func rapidEBDrawPublish(rt *rapid.T, name string, subTopics, nonMatch []string) rapidEBPublished {
	kind := rapid.IntRange(0, 9).Draw(rt, name+"Kind")
	switch {
	case kind < 6:
		topic := subTopics[rapid.IntRange(0, len(subTopics)-1).Draw(rt, name+"Topic")]
		return rapidEBPublished{topic: topic, tag: name}
	case kind < 9:
		topic := nonMatch[rapid.IntRange(0, len(nonMatch)-1).Draw(rt, name+"NonMatchTopic")]
		return rapidEBPublished{topic: topic, tag: name}
	default:
		return rapidEBPublished{topic: "rapid.not-a-host-topic", tag: name}
	}
}

// TestRapidEventBusStartupRecording checks the startingSub startup-recording
// invariant (Refs #40625): bounded startup buffering, exact gap merge with
// restored state, exact delivery order against an independent reference model,
// and clean teardown on store failure, cancellation or Close.
func TestRapidEventBusStartupRecording(t *testing.T) {
	hostTopics := rapidEBHostTopics(t)
	if len(hostTopics) < 3 {
		t.Fatalf("need at least three host topics, got %v", hostTopics)
	}
	topic0, topic1, nonMatch0 := hostTopics[0], hostTopics[1], hostTopics[2]
	hits := map[string]int{}
	record := func(name string, cond bool) {
		if cond {
			hits[name]++
		}
	}

	check := func(tb rapidEBFailer, sch rapidEBStartupSchedule) {
		tb.Helper()
		record("cap-one", sch.capacity == 1)
		record("cap-more", sch.capacity > 1)
		record("restored", sch.restored)
		record("fresh", !sch.restored)
		record("head", sch.head)
		restoredPending := sch.tailCount
		if sch.head {
			restoredPending++
		}
		record("restored-over-capacity", sch.restored && restoredPending > sch.capacity)
		record("restored-within-capacity", sch.restored && restoredPending <= sch.capacity)

		store := newStartupGateStore()
		if sch.restored {
			store.seed(sch.restoredState())
		}
		loadGate := store.blockLoad()
		saveGate := store.blockSave(1)
		sentinel := errors.New("rapid: store failure")
		if sch.loadOutcome == "error" {
			store.failLoad(sentinel)
		}
		if sch.loadOutcome == "ok" && sch.saveOutcome == "error" {
			store.failSave(1, sentinel)
		}

		rec := &rapidEBChanRecorder{ch: make(chan struct{}, 256)}
		bus := New(store)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		cfg := NewSubscriber("rapid/startup", "rapid", sch.subTopics, rec.notify).WithDurable().WithQueue(sch.capacity)
		subErr := make(chan error, 1)
		go func() {
			subErr <- bus.Subscribe(ctx, cfg)
		}()
		rapidEBAwaitSignal(tb, "Load to start", loadGate.entered)
		st := startupEntry(bus, "rapid/startup")
		if st == nil {
			tb.Fatal("starting subscription entry missing during Load")
		}

		matching1 := 0
		for _, ev := range sch.burst1 {
			bus.Publish(ev.topic, map[string]any{"tag": ev.tag})
			if rapidEBModelMatches(ev, sch.subTopics) {
				matching1++
			}
			record("nonmatch-host", IsHostTopic(ev.topic) && !rapidEBModelMatches(ev, sch.subTopics))
			record("nonhost", !IsHostTopic(ev.topic))
			buffered, dropped, _ := startupSnapshot(st)
			if len(buffered) > sch.capacity {
				tb.Fatalf("after burst1 publish %s: buffered len = %d, want <= %d", ev.tag, len(buffered), sch.capacity)
			}
			if want := max(0, matching1-sch.capacity); dropped != want {
				tb.Fatalf("after burst1 publish %s: dropped = %d, want %d", ev.tag, dropped, want)
			}
		}
		record("overflow-load", matching1 > sch.capacity)
		record("no-overflow-load", matching1 <= sch.capacity)

		if sch.loadOutcome != "ok" {
			record("load-"+sch.loadOutcome, true)
			switch sch.loadOutcome {
			case "cancel":
				cancel()
				close(loadGate.release)
			case "close":
				closed := make(chan struct{})
				go func() {
					bus.Close()
					close(closed)
				}()
				rapidEBAwaitSignal(tb, "Close during Load", closed)
				close(loadGate.release)
			default:
				close(loadGate.release)
			}
			err := rapidEBAwaitErr(tb, "Subscribe", subErr)
			switch sch.loadOutcome {
			case "error":
				if !errors.Is(err, sentinel) {
					tb.Fatalf("Subscribe() error = %v, want %v", err, sentinel)
				}
			case "cancel":
				if !errors.Is(err, context.Canceled) {
					tb.Fatalf("Subscribe() error = %v, want context.Canceled", err)
				}
			case "close":
				if !errors.Is(err, ErrClosed) {
					tb.Fatalf("Subscribe() error = %v, want ErrClosed", err)
				}
			}
			rapidEBAssertStartupCleaned(tb, bus, st, "rapid/startup")
			bus.Publish(sch.subTopics[0], map[string]any{"tag": "after-failure"})
			if got := rec.count(); got != 0 {
				tb.Fatalf("deliveries after failed start = %d, want 0", got)
			}
			bus.Close()
			return
		}
		record("load-ok", true)

		close(loadGate.release)
		rapidEBAwaitSignal(tb, "initial Save to start", saveGate.entered)
		matching2 := 0
		for _, ev := range sch.burst2 {
			bus.Publish(ev.topic, map[string]any{"tag": ev.tag})
			if rapidEBModelMatches(ev, sch.subTopics) {
				matching2++
			}
			record("nonmatch-host", IsHostTopic(ev.topic) && !rapidEBModelMatches(ev, sch.subTopics))
			record("nonhost", !IsHostTopic(ev.topic))
			buffered, dropped, _ := startupSnapshot(st)
			if len(buffered) > sch.capacity {
				tb.Fatalf("after burst2 publish %s: buffered len = %d, want <= %d", ev.tag, len(buffered), sch.capacity)
			}
			if want := max(0, matching2-sch.capacity); dropped != want {
				tb.Fatalf("after burst2 publish %s: dropped = %d, want %d", ev.tag, dropped, want)
			}
		}
		record("overflow-save", matching2 > sch.capacity)
		record("no-overflow-save", matching2 <= sch.capacity)

		if sch.saveOutcome != "ok" {
			record("save-"+sch.saveOutcome, true)
			switch sch.saveOutcome {
			case "cancel":
				cancel()
				close(saveGate.release)
			case "close":
				closed := make(chan struct{})
				go func() {
					bus.Close()
					close(closed)
				}()
				rapidEBAwaitSignal(tb, "Close during initial Save", closed)
				close(saveGate.release)
			default:
				close(saveGate.release)
			}
			err := rapidEBAwaitErr(tb, "Subscribe", subErr)
			switch sch.saveOutcome {
			case "error":
				if !errors.Is(err, sentinel) {
					tb.Fatalf("Subscribe() error = %v, want %v", err, sentinel)
				}
			case "cancel":
				if !errors.Is(err, context.Canceled) {
					tb.Fatalf("Subscribe() error = %v, want context.Canceled", err)
				}
			case "close":
				if !errors.Is(err, ErrClosed) {
					tb.Fatalf("Subscribe() error = %v, want ErrClosed", err)
				}
			}
			rapidEBAssertStartupCleaned(tb, bus, st, "rapid/startup")
			bus.Publish(sch.subTopics[0], map[string]any{"tag": "after-failure"})
			if got := rec.count(); got != 0 {
				tb.Fatalf("deliveries after failed start = %d, want 0", got)
			}
			bus.Close()
			return
		}
		record("save-ok", true)

		model := rapidEBModelFromSchedule(sch)
		validateRapidEBModel(tb, model)
		expectedGap := model.gapBeforeDelivery()
		startupWants := model.drainDeliveries()
		rapidEBValidateWants(tb, startupWants)

		close(saveGate.release)
		err := rapidEBAwaitErr(tb, "Subscribe", subErr)
		if expectedGap != nil {
			record("gap-returned", true)
			if !errors.Is(err, ErrGap) {
				tb.Fatalf("Subscribe() error = %v, want ErrGap", err)
			}
			var gap *GapError
			if !errors.As(err, &gap) || gap.From() != expectedGap.from || gap.To() != expectedGap.to {
				tb.Fatalf("Subscribe() gap = %+v, want %d..%d", gap, expectedGap.from, expectedGap.to)
			}
			if got, want := rapidEBSortedStrings(gap.Topics()), rapidEBSortedStrings(expectedGap.topics); !reflect.DeepEqual(got, want) {
				tb.Fatalf("Subscribe() gap topics = %v, want %v", got, want)
			}
		} else {
			record("no-gap-returned", true)
			if err != nil {
				tb.Fatalf("Subscribe() error = %v, want nil", err)
			}
		}

		rapidEBWaitCount(tb, rec, len(startupWants))
		rapidEBWait(tb, "startup deliveries to settle", func() bool {
			fs := rapidEBSubFullState(bus, "rapid/startup")
			return fs.ok && fs.delivered == model.delivered && fs.nextSeq == model.nextSeq && fs.floor == model.floor &&
				fs.pending == 0 && !fs.inflight && fs.gap == nil
		})
		got := rec.snapshot()
		if len(got) != len(startupWants) {
			tb.Fatalf("startup deliveries = %d (%+v), want %d", len(got), got, len(startupWants))
		}
		for i, want := range startupWants {
			rapidEBCompareDelivery(tb, i, got[i], want)
		}

		expectedCount := len(startupWants)
		for _, ev := range sch.postCommit {
			bus.Publish(ev.topic, map[string]any{"tag": ev.tag})
			if !rapidEBModelMatches(ev, sch.subTopics) {
				if rec.count() != expectedCount {
					tb.Fatalf("non-matching post-commit publish %s delivered an event", ev.tag)
				}
				continue
			}
			want, seq := model.deliverPublished(ev.topic, ev.tag)
			expectedCount++
			record("post-commit", true)
			rapidEBWaitCount(tb, rec, expectedCount)
			rapidEBWait(tb, "post-commit delivery to settle", func() bool {
				fs := rapidEBSubFullState(bus, "rapid/startup")
				return fs.ok && fs.delivered == seq && fs.pending == 0 && !fs.inflight && fs.gap == nil
			})
			got = rec.snapshot()
			if len(got) != expectedCount {
				tb.Fatalf("post-commit deliveries = %d, want %d", len(got), expectedCount)
			}
			rapidEBCompareDelivery(tb, expectedCount-1, got[expectedCount-1], want)
		}

		rapidEBWait(tb, "final persisted state", func() bool {
			state, ok := store.state("rapid/startup")
			return ok && state.delivered == model.delivered && state.nextSeq == model.nextSeq &&
				state.floor == model.floor && len(state.pending) == 0
		})
		st.mu.Lock()
		done, buffered, dropped, topics := st.done, len(st.buffered), st.dropped, len(st.topics)
		st.mu.Unlock()
		if !done || buffered != 0 || dropped != 0 || topics != 0 {
			tb.Fatalf("after commit: done=%v buffered=%d dropped=%d topics=%d, want done and empty",
				done, buffered, dropped, topics)
		}
		if entry := startupEntry(bus, "rapid/startup"); entry != nil {
			tb.Fatal("starting entry leaked after commit")
		}
		record("commit", true)
		bus.Close()
	}

	mk := func(topic, tag string) rapidEBPublished {
		return rapidEBPublished{topic: topic, tag: tag}
	}
	witnesses := []rapidEBStartupSchedule{
		{
			capacity: 1, subTopics: []string{topic0},
			burst1:      []rapidEBPublished{mk(topic0, "b1-0"), mk(topic0, "b1-1")},
			loadOutcome: "ok",
			burst2:      []rapidEBPublished{mk(topic0, "b2-0")},
			saveOutcome: "ok",
			postCommit:  []rapidEBPublished{mk(topic0, "p-0")},
		},
		{
			capacity: 3, subTopics: []string{topic0},
			restored: true, delivered: 1, floor: 4, head: true, tailCount: 1,
			burst1: []rapidEBPublished{
				mk(topic0, "b1-0"), mk(topic0, "b1-1"), mk(topic0, "b1-2"), mk(topic0, "b1-3"), mk(topic0, "b1-4"),
			},
			loadOutcome: "ok",
			saveOutcome: "ok",
		},
		{
			capacity: 2, subTopics: []string{topic0},
			restored: true, delivered: 0, floor: 0, tailCount: 2,
			burst1:      []rapidEBPublished{mk(topic0, "b1-0")},
			loadOutcome: "ok",
			saveOutcome: "ok",
		},
		{
			capacity: 2, subTopics: []string{topic0, topic1},
			burst1: []rapidEBPublished{
				mk(topic0, "b1-0"), mk(topic1, "b1-1"), mk(topic0, "b1-2"), mk(topic0, "b1-3"),
				mk(nonMatch0, "b1-x"), mk("rapid.not-a-host-topic", "b1-y"),
			},
			loadOutcome: "ok",
			burst2: []rapidEBPublished{
				mk(topic0, "b2-0"), mk(topic1, "b2-1"), mk(topic1, "b2-2"), mk(nonMatch0, "b2-x"),
			},
			saveOutcome: "ok",
			postCommit: []rapidEBPublished{
				mk(topic0, "p-0"), mk(nonMatch0, "p-x"), mk("rapid.not-a-host-topic", "p-y"), mk(topic1, "p-1"),
			},
		},
		{
			capacity: 2, subTopics: []string{topic0},
			burst1:      []rapidEBPublished{mk(topic0, "b1-0"), mk(topic0, "b1-1"), mk(topic0, "b1-2")},
			loadOutcome: "error",
		},
		{
			capacity: 2, subTopics: []string{topic0},
			burst1:      []rapidEBPublished{mk(topic0, "b1-0")},
			loadOutcome: "cancel",
		},
		{
			capacity: 2, subTopics: []string{topic0},
			burst1:      []rapidEBPublished{mk(topic0, "b1-0"), mk(topic0, "b1-1")},
			loadOutcome: "close",
		},
		{
			capacity: 2, subTopics: []string{topic0},
			loadOutcome: "ok",
			burst2:      []rapidEBPublished{mk(topic0, "b2-0"), mk(topic0, "b2-1"), mk(topic0, "b2-2")},
			saveOutcome: "error",
		},
		{
			capacity: 2, subTopics: []string{topic0},
			loadOutcome: "ok",
			burst2:      []rapidEBPublished{mk(topic0, "b2-0")},
			saveOutcome: "cancel",
		},
		{
			capacity: 2, subTopics: []string{topic0},
			loadOutcome: "ok",
			burst2:      []rapidEBPublished{mk(topic0, "b2-0"), mk(topic0, "b2-1")},
			saveOutcome: "close",
		},
		{
			capacity: 2, subTopics: []string{topic0},
			loadOutcome: "ok",
			saveOutcome: "ok",
		},
		{
			capacity: 2, subTopics: []string{topic0},
			restored: true, delivered: 0, floor: 2,
			loadOutcome: "ok",
			saveOutcome: "ok",
		},
		{
			capacity: 2, subTopics: []string{topic0},
			restored: true, delivered: 0, floor: 0, tailCount: 5,
			burst1:      []rapidEBPublished{mk(topic0, "b1-0"), mk(topic0, "b1-1"), mk(topic0, "b1-2")},
			loadOutcome: "ok",
			saveOutcome: "ok",
		},
		{
			capacity: 2, subTopics: []string{topic0},
			restored: true, delivered: 0, floor: 0, tailCount: 5,
			loadOutcome: "ok",
			saveOutcome: "ok",
		},
		{
			capacity: 2, subTopics: []string{topic0},
			restored: true, delivered: 1, floor: 4, head: true, tailCount: 3,
			loadOutcome: "ok",
			saveOutcome: "ok",
		},
		{
			capacity: 2, subTopics: []string{topic0},
			restored: true, delivered: 0, floor: 0, tailCount: 5,
			burst1:      []rapidEBPublished{mk(topic0, "b1-0")},
			loadOutcome: "ok",
			saveOutcome: "ok",
		},
	}
	for _, sch := range witnesses {
		check(t, sch)
	}

	rapid.Check(t, func(rt *rapid.T) {
		subTopics, nonMatch := rapidEBDrawTopics(rt, hostTopics)
		capacity := rapid.IntRange(1, 4).Draw(rt, "capacity")
		sch := rapidEBStartupSchedule{capacity: capacity, subTopics: subTopics}
		sch.restored = rapid.Bool().Draw(rt, "restored")
		if sch.restored {
			sch.delivered = rapid.Uint64Range(0, 4).Draw(rt, "delivered")
			floorDelta := rapid.IntRange(0, 3).Draw(rt, "floorDelta")
			sch.floor = sch.delivered + uint64(floorDelta)
			sch.head = floorDelta >= 2 && rapid.Bool().Draw(rt, "head")
			sch.tailCount = rapid.IntRange(0, capacity+3).Draw(rt, "tailCount")
		}
		n1 := rapid.IntRange(0, capacity+4).Draw(rt, "burst1N")
		for i := range n1 {
			sch.burst1 = append(sch.burst1, rapidEBDrawPublish(rt, fmt.Sprintf("b1-%d", i), subTopics, nonMatch))
		}
		sch.loadOutcome = rapid.SampledFrom([]string{"ok", "ok", "ok", "ok", "error", "cancel", "close"}).Draw(rt, "loadOutcome")
		if sch.loadOutcome == "ok" {
			n2 := rapid.IntRange(0, capacity+4).Draw(rt, "burst2N")
			for i := range n2 {
				sch.burst2 = append(sch.burst2, rapidEBDrawPublish(rt, fmt.Sprintf("b2-%d", i), subTopics, nonMatch))
			}
			sch.saveOutcome = rapid.SampledFrom([]string{"ok", "ok", "ok", "ok", "error", "cancel", "close"}).Draw(rt, "saveOutcome")
			if sch.saveOutcome == "ok" {
				n3 := rapid.IntRange(0, 3).Draw(rt, "postN")
				for i := range n3 {
					sch.postCommit = append(sch.postCommit, rapidEBDrawPublish(rt, fmt.Sprintf("p-%d", i), subTopics, nonMatch))
				}
			}
		}
		check(rt, sch)
	})
	for _, name := range []string{
		"load-ok", "load-error", "load-cancel", "load-close",
		"save-ok", "save-error", "save-cancel", "save-close",
		"cap-one", "cap-more", "restored", "fresh", "head",
		"restored-over-capacity", "restored-within-capacity",
		"overflow-load", "no-overflow-load", "overflow-save", "no-overflow-save",
		"gap-returned", "no-gap-returned", "post-commit", "nonmatch-host", "nonhost", "commit",
	} {
		if hits[name] == 0 {
			t.Fatalf("startup schedule generator missed branch %q: %v", name, hits)
		}
	}
}

// TestRapidEventBusStartupConcurrentPublish checks that concurrent publishers
// racing Store.Load, restore and the initial Save keep the startup buffer
// bounded and that every recorded event is either delivered or covered by a
// gap, with per-publisher order preserved.
func TestRapidEventBusStartupConcurrentPublish(t *testing.T) {
	hostTopics := rapidEBHostTopics(t)
	topic, nonMatch := hostTopics[0], hostTopics[1]
	hits := map[string]int{}
	record := func(name string, cond bool) {
		if cond {
			hits[name]++
		}
	}

	check := func(tb rapidEBFailer, capacity, nPubs, perPub, restoredN int, releaseWhilePublishing bool) {
		tb.Helper()
		total := nPubs * perPub
		totalSeq := uint64(restoredN + total)
		droppedSeq := uint64(0)
		if totalSeq > uint64(capacity) {
			droppedSeq = totalSeq - uint64(capacity)
		}
		record("gap", droppedSeq > 0)
		record("no-gap", droppedSeq == 0)
		record("restored", restoredN > 0)
		record("fresh", restoredN == 0)
		record("restored-over-capacity", restoredN > capacity)
		record("restored-within-capacity", restoredN > 0 && restoredN <= capacity)
		record("cap-one", capacity == 1)
		record("cap-more", capacity > 1)
		record("concurrent-release", releaseWhilePublishing)
		record("blocked-release", !releaseWhilePublishing)

		store := newStartupGateStore()
		if restoredN > 0 {
			state := Subscription{
				id: "rapid/concurrent", extension: "rapid", topics: []string{topic}, durable: true,
				nextSeq: uint64(restoredN) + 1, delivered: 0, floor: 0,
			}
			for i := 1; i <= restoredN; i++ {
				seq := uint64(i)
				state.pending = append(state.pending, Record{
					seq: seq, topic: topic, payload: json.RawMessage(fmt.Sprintf(`{"tag":"r%d"}`, seq)), at: time.Unix(int64(seq), 0).UTC(),
				})
			}
			store.seed(state)
		}
		loadGate := store.blockLoad()
		saveGate := store.blockSave(1)
		rec := &rapidEBChanRecorder{ch: make(chan struct{}, 256)}
		bus := New(store)
		cfg := NewSubscriber("rapid/concurrent", "rapid", []string{topic}, rec.notify).WithDurable().WithQueue(capacity)
		subErr := make(chan error, 1)
		go func() {
			subErr <- bus.Subscribe(context.Background(), cfg)
		}()
		rapidEBAwaitSignal(tb, "Load to start", loadGate.entered)
		st := startupEntry(bus, "rapid/concurrent")
		if st == nil {
			tb.Fatal("starting subscription entry missing during Load")
		}

		var wg sync.WaitGroup
		for p := range nPubs {
			wg.Add(1)
			go func(p int) {
				defer wg.Done()
				for i := range perPub {
					// Interleave a non-matching host topic; it must never be recorded.
					bus.Publish(nonMatch, map[string]any{"tag": fmt.Sprintf("x%d-%d", p, i)})
					bus.Publish(topic, map[string]any{"tag": fmt.Sprintf("p%d-%d", p, i)})
				}
			}(p)
		}
		if releaseWhilePublishing {
			close(loadGate.release)
			rapidEBAwaitSignal(tb, "initial Save to start", saveGate.entered)
		}
		wg.Wait()
		if !releaseWhilePublishing {
			// All publishers finished while Load is still blocked.
			buffered, dropped, _ := startupSnapshot(st)
			if len(buffered) > capacity || dropped != max(0, total-capacity) {
				tb.Fatalf("after concurrent burst during Load: buffered=%d dropped=%d, want <=%d and %d",
					len(buffered), dropped, capacity, max(0, total-capacity))
			}
			close(loadGate.release)
			rapidEBAwaitSignal(tb, "initial Save to start", saveGate.entered)
		}
		// The Save gate is now entered and every publisher has finished, so the
		// startup buffer is quiescent and must be bounded.
		if buffered, _, _ := startupSnapshot(st); len(buffered) > capacity {
			tb.Fatalf("startup buffer len = %d after concurrent burst, want <= %d", len(buffered), capacity)
		}
		close(saveGate.release)
		err := rapidEBAwaitErr(tb, "Subscribe", subErr)
		if droppedSeq > 0 {
			if !errors.Is(err, ErrGap) {
				tb.Fatalf("Subscribe() error = %v, want ErrGap", err)
			}
			var gap *GapError
			if !errors.As(err, &gap) || gap.From() != 1 || gap.To() != droppedSeq {
				tb.Fatalf("Subscribe() gap = %+v, want 1..%d", gap, droppedSeq)
			}
		} else if err != nil {
			tb.Fatalf("Subscribe() error = %v, want nil", err)
		}
		wantEvents := int(totalSeq - droppedSeq)
		if droppedSeq > 0 {
			wantEvents++
		}
		rapidEBWaitCount(tb, rec, wantEvents)
		rapidEBWait(tb, "concurrent startup deliveries to settle", func() bool {
			fs := rapidEBSubFullState(bus, "rapid/concurrent")
			return fs.ok && fs.delivered == totalSeq && fs.nextSeq == totalSeq+1 && fs.floor == droppedSeq &&
				fs.pending == 0 && !fs.inflight && fs.gap == nil
		})
		got := rec.snapshot()
		if len(got) != wantEvents {
			tb.Fatalf("deliveries = %d, want %d", len(got), wantEvents)
		}
		idx := 0
		if droppedSeq > 0 {
			gapView := got[0]
			if gapView.event != "event.gap" || gapView.params["from"] != 1 || gapView.params["to"] != int(droppedSeq) {
				tb.Fatalf("first delivery = %+v, want gap 1..%d", gapView, droppedSeq)
			}
			if topics, _ := gapView.params["topics"].([]string); !reflect.DeepEqual(topics, []string{topic}) {
				tb.Fatalf("gap topics = %v, want [%s]", gapView.params["topics"], topic)
			}
			idx = 1
		}
		nextRestored := uint64(1)
		if droppedSeq >= uint64(restoredN) {
			nextRestored = uint64(restoredN) + 1
		} else {
			nextRestored = droppedSeq + 1
		}
		lastIndex := map[int]int{}
		seen := map[string]bool{}
		delivered := 0
		for _, ev := range got[idx:] {
			if ev.event != "event."+topic {
				tb.Fatalf("unexpected delivery %+v", ev)
			}
			tag, _ := ev.params["tag"].(string)
			if seen[tag] {
				tb.Fatalf("event %q delivered twice", tag)
			}
			seen[tag] = true
			delivered++
			var seq uint64
			if _, scanErr := fmt.Sscanf(tag, "r%d", &seq); scanErr == nil {
				if seq != nextRestored {
					tb.Fatalf("restored event %q out of order, want r%d", tag, nextRestored)
				}
				nextRestored++
				continue
			}
			if nextRestored <= uint64(restoredN) {
				tb.Fatalf("startup event %q delivered before restored r%d", tag, nextRestored)
			}
			var p, i int
			if _, scanErr := fmt.Sscanf(tag, "p%d-%d", &p, &i); scanErr != nil {
				tb.Fatalf("unexpected event tag %q", tag)
			}
			if prev, ok := lastIndex[p]; ok && i <= prev {
				tb.Fatalf("publisher %d order regressed: %d after %d", p, i, prev)
			}
			lastIndex[p] = i
		}
		if delivered != int(totalSeq-droppedSeq) {
			tb.Fatalf("delivered events = %d, want %d", delivered, totalSeq-droppedSeq)
		}
		if nextRestored != uint64(restoredN)+1 {
			tb.Fatalf("restored events delivered through r%d, want r%d", nextRestored-1, restoredN)
		}
		rapidEBWait(tb, "final concurrent persisted state", func() bool {
			state, ok := store.state("rapid/concurrent")
			return ok && state.delivered == totalSeq && state.nextSeq == totalSeq+1 &&
				state.floor == droppedSeq && len(state.pending) == 0
		})
		bus.Close()
	}

	for _, w := range []struct {
		capacity                int
		nPubs, perPub, restored int
		releaseWhilePublishing  bool
	}{
		{1, 2, 2, 0, false},
		{2, 2, 1, 0, true},
		{3, 2, 2, 2, true},
		{4, 2, 2, 4, false},
		{2, 2, 2, 3, true},
		{3, 2, 1, 4, false},
	} {
		check(t, w.capacity, w.nPubs, w.perPub, w.restored, w.releaseWhilePublishing)
	}
	rapid.Check(t, func(rt *rapid.T) {
		capacity := rapid.IntRange(1, 4).Draw(rt, "capacity")
		nPubs := rapid.IntRange(2, 4).Draw(rt, "nPubs")
		perPub := rapid.IntRange(1, 4).Draw(rt, "perPub")
		restoredN := rapid.IntRange(0, capacity+3).Draw(rt, "restoredN")
		releaseWhilePublishing := rapid.Bool().Draw(rt, "releaseWhilePublishing")
		check(rt, capacity, nPubs, perPub, restoredN, releaseWhilePublishing)
	})
	for _, name := range []string{
		"gap", "no-gap", "restored", "fresh", "restored-over-capacity", "restored-within-capacity",
		"cap-one", "cap-more", "concurrent-release", "blocked-release",
	} {
		if hits[name] == 0 {
			t.Fatalf("concurrent startup generator missed branch %q: %v", name, hits)
		}
	}
}

// TestRapidEventBusStartupCommitWindowPublish checks the commit-window
// interleavings of Subscribe (Refs #40625): Publish racing the gated post-drain
// Save, both the direct done path and the failed/aborted path, and rollback to
// the state persisted by the initial Save on failure.
func TestRapidEventBusStartupCommitWindowPublish(t *testing.T) {
	hostTopics := rapidEBHostTopics(t)
	if len(hostTopics) < 3 {
		t.Fatalf("need at least three host topics, got %v", hostTopics)
	}
	topic0, topic1, nonMatch0 := hostTopics[0], hostTopics[1], hostTopics[2]
	hits := map[string]int{}
	record := func(name string, cond bool) {
		if cond {
			hits[name]++
		}
	}

	check := func(tb rapidEBFailer, sch rapidEBCommitSchedule) {
		tb.Helper()
		record("save-ok", sch.saveOutcome == "ok")
		record("save-error", sch.saveOutcome == "error")
		record("cap-one", sch.capacity == 1)
		record("cap-more", sch.capacity > 1)
		record("restored", sch.restored)
		record("fresh", !sch.restored)
		record("head", sch.head)
		restoredPending := sch.tailCount
		if sch.head {
			restoredPending++
		}
		record("restored-over-capacity", sch.restored && restoredPending > sch.capacity)
		record("restored-within-capacity", sch.restored && restoredPending <= sch.capacity)

		store := newStartupGateStore()
		if sch.restored {
			store.seed(sch.restoredState())
		}
		loadGate := store.blockLoad()
		saveGate1 := store.blockSave(1)
		saveGate2 := store.blockSave(2)
		sentinel := errors.New("rapid: post-drain save failure")
		if sch.saveOutcome == "error" {
			store.failSave(2, sentinel)
		}

		rec := &rapidEBChanRecorder{ch: make(chan struct{}, 256)}
		bus := New(store)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		cfg := NewSubscriber("rapid/startup", "rapid", sch.subTopics, rec.notify).WithDurable().WithQueue(sch.capacity)
		subErr := make(chan error, 1)
		go func() {
			subErr <- bus.Subscribe(ctx, cfg)
		}()
		rapidEBAwaitSignal(tb, "Load to start", loadGate.entered)
		st := startupEntry(bus, "rapid/startup")
		if st == nil {
			tb.Fatal("starting subscription entry missing during Load")
		}
		for _, ev := range sch.burst1 {
			bus.Publish(ev.topic, map[string]any{"tag": ev.tag})
			buffered, _, _ := startupSnapshot(st)
			if len(buffered) > sch.capacity {
				tb.Fatalf("after burst1 publish %s: buffered len = %d, want <= %d", ev.tag, len(buffered), sch.capacity)
			}
		}
		close(loadGate.release)
		rapidEBAwaitSignal(tb, "initial Save to start", saveGate1.entered)
		for _, ev := range sch.burst2 {
			bus.Publish(ev.topic, map[string]any{"tag": ev.tag})
			buffered, _, _ := startupSnapshot(st)
			if len(buffered) > sch.capacity {
				tb.Fatalf("after burst2 publish %s: buffered len = %d, want <= %d", ev.tag, len(buffered), sch.capacity)
			}
		}
		close(saveGate1.release)
		rapidEBAwaitSignal(tb, "post-drain Save to start", saveGate2.entered)
		st.mu.Lock()
		done := st.done
		st.mu.Unlock()
		if !done {
			tb.Fatal("starting entry is not marked done during post-drain Save")
		}

		if sch.saveOutcome == "error" {
			payload := newStartupBlockingPayload()
			pubDone := make(chan struct{})
			go func() {
				bus.Publish(sch.subTopics[0], map[string]any{"tag": "blocked", "gate": payload})
				close(pubDone)
			}()
			rapidEBAwaitSignal(tb, "commit-window Publish to enter marshal", payload.entered)
			close(saveGate2.release)
			err := rapidEBAwaitErr(tb, "Subscribe", subErr)
			if !errors.Is(err, sentinel) {
				payload.unblock()
				tb.Fatalf("Subscribe() error = %v, want %v", err, sentinel)
			}
			payload.unblock()
			rapidEBAwaitSignal(tb, "commit-window Publish to return", pubDone)
			rapidEBAssertCommitFailed(tb, bus, st, "rapid/startup", rec)

			base := rapidEBModelFromStream(sch.capacity, sch.subTopics, sch.restored, sch.delivered, sch.floor, sch.head, sch.tailCount, sch.burst1)
			validateRapidEBModel(tb, base)
			rapidEBAssertPersistedModel(tb, store, "rapid/startup", base)

			retryModel := rapidEBCloneForRestore(base)
			validateRapidEBModel(tb, retryModel)
			retryGap := retryModel.gapBeforeDelivery()
			retryWants := retryModel.drainDeliveries()
			rapidEBValidateWants(tb, retryWants)
			record("retry-gap", retryGap != nil)
			record("retry-no-gap", retryGap == nil)

			retryRec := &rapidEBChanRecorder{ch: make(chan struct{}, 256)}
			retryBus := New(store)
			retryCfg := NewSubscriber("rapid/startup", "rapid", sch.subTopics, retryRec.notify).WithDurable().WithQueue(sch.capacity)
			retryErrCh := make(chan error, 1)
			go func() {
				retryErrCh <- retryBus.Subscribe(ctx, retryCfg)
			}()
			retryErr := rapidEBAwaitErr(tb, "retry Subscribe", retryErrCh)
			if retryGap != nil {
				if !errors.Is(retryErr, ErrGap) {
					tb.Fatalf("retry Subscribe() error = %v, want ErrGap", retryErr)
				}
				var gap *GapError
				if !errors.As(retryErr, &gap) || gap.From() != retryGap.from || gap.To() != retryGap.to {
					tb.Fatalf("retry Subscribe() gap = %+v, want %d..%d", gap, retryGap.from, retryGap.to)
				}
				if topics := gap.Topics(); len(topics) != 0 {
					tb.Fatalf("retry gap topics = %v, want none after restart", topics)
				}
			} else if retryErr != nil {
				tb.Fatalf("retry Subscribe() error = %v, want nil", retryErr)
			}
			rapidEBWaitCount(tb, retryRec, len(retryWants))
			rapidEBWait(tb, "retry deliveries to settle", func() bool {
				fs := rapidEBSubFullState(retryBus, "rapid/startup")
				return fs.ok && fs.delivered == retryModel.delivered && fs.nextSeq == retryModel.nextSeq &&
					fs.floor == retryModel.floor && fs.pending == 0 && !fs.inflight && fs.gap == nil
			})
			got := retryRec.snapshot()
			if len(got) != len(retryWants) {
				tb.Fatalf("retry deliveries = %d, want %d", len(got), len(retryWants))
			}
			for i, want := range retryWants {
				rapidEBCompareDelivery(tb, i, got[i], want)
			}
			retryBus.Close()
			bus.Close()
			return
		}

		gapModel := rapidEBModelFromStream(sch.capacity, sch.subTopics, sch.restored, sch.delivered, sch.floor, sch.head, sch.tailCount, sch.burst1, sch.burst2)
		validateRapidEBModel(tb, gapModel)
		expectedGap := gapModel.gapBeforeDelivery()
		finalModel := rapidEBModelFromStream(sch.capacity, sch.subTopics, sch.restored, sch.delivered, sch.floor, sch.head, sch.tailCount, sch.burst1, sch.burst2, sch.commitWin)
		validateRapidEBModel(tb, finalModel)
		finalWants := finalModel.drainDeliveries()
		rapidEBValidateWants(tb, finalWants)

		var wg sync.WaitGroup
		expectedNext := gapModel.nextSeq
		matchingWin := 0
		nonMatchingWin := false
		for _, ev := range sch.commitWin {
			record("nonmatch-host", IsHostTopic(ev.topic) && !rapidEBModelMatches(ev, sch.subTopics))
			record("nonhost", !IsHostTopic(ev.topic))
			if !rapidEBModelMatches(ev, sch.subTopics) {
				nonMatchingWin = true
				bus.Publish(ev.topic, map[string]any{"tag": ev.tag})
				st.s.mu.Lock()
				next := st.s.nextSeq
				st.s.mu.Unlock()
				if next != expectedNext {
					tb.Fatalf("non-matching commit-window publish %s advanced nextSeq to %d, want %d", ev.tag, next, expectedNext)
				}
				continue
			}
			expectedNext++
			matchingWin++
			wg.Add(1)
			go func(ev rapidEBPublished) {
				defer wg.Done()
				bus.Publish(ev.topic, map[string]any{"tag": ev.tag})
			}(ev)
			rapidEBWait(tb, "commit-window append "+ev.tag, func() bool {
				st.s.mu.Lock()
				defer st.s.mu.Unlock()
				return st.s.nextSeq == expectedNext
			})
		}
		close(saveGate2.release)
		err := rapidEBAwaitErr(tb, "Subscribe", subErr)
		if expectedGap != nil {
			record("gap-returned", true)
			if !errors.Is(err, ErrGap) {
				tb.Fatalf("Subscribe() error = %v, want ErrGap", err)
			}
			var gap *GapError
			if !errors.As(err, &gap) || gap.From() != expectedGap.from || gap.To() != expectedGap.to {
				tb.Fatalf("Subscribe() gap = %+v, want %d..%d", gap, expectedGap.from, expectedGap.to)
			}
			if got, want := rapidEBSortedStrings(gap.Topics()), rapidEBSortedStrings(expectedGap.topics); !reflect.DeepEqual(got, want) {
				tb.Fatalf("Subscribe() gap topics = %v, want %v", got, want)
			}
		} else {
			record("no-gap-returned", true)
			if err != nil {
				tb.Fatalf("Subscribe() error = %v, want nil", err)
			}
		}
		wg.Wait()
		record("commit-window-matching", matchingWin > 0)
		record("commit-window-nonmatching", nonMatchingWin)
		record("commit-window-overflow", finalModel.floor > gapModel.floor)
		record("commit-window-no-overflow", finalModel.floor == gapModel.floor)

		rapidEBWaitCount(tb, rec, len(finalWants))
		rapidEBWait(tb, "commit-window deliveries to settle", func() bool {
			fs := rapidEBSubFullState(bus, "rapid/startup")
			return fs.ok && fs.delivered == finalModel.delivered && fs.nextSeq == finalModel.nextSeq &&
				fs.floor == finalModel.floor && fs.pending == 0 && !fs.inflight && fs.gap == nil
		})
		got := rec.snapshot()
		if len(got) != len(finalWants) {
			tb.Fatalf("commit-window deliveries = %d, want %d", len(got), len(finalWants))
		}
		for i, want := range finalWants {
			rapidEBCompareDelivery(tb, i, got[i], want)
		}
		rapidEBWait(tb, "final persisted state", func() bool {
			state, ok := store.state("rapid/startup")
			return ok && state.delivered == finalModel.delivered && state.nextSeq == finalModel.nextSeq &&
				state.floor == finalModel.floor && len(state.pending) == 0
		})
		st.mu.Lock()
		done, buffered, dropped, topics := st.done, len(st.buffered), st.dropped, len(st.topics)
		st.mu.Unlock()
		if !done || buffered != 0 || dropped != 0 || topics != 0 {
			tb.Fatalf("after commit: done=%v buffered=%d dropped=%d topics=%d, want done and empty",
				done, buffered, dropped, topics)
		}
		if entry := startupEntry(bus, "rapid/startup"); entry != nil {
			tb.Fatal("starting entry leaked after commit")
		}
		if got := bus.DurableSubscriptions(); got != 1 {
			tb.Fatalf("DurableSubscriptions() = %d, want 1", got)
		}
		record("commit", true)
		bus.Close()
	}

	mk := func(topic, tag string) rapidEBPublished {
		return rapidEBPublished{topic: topic, tag: tag}
	}
	witnesses := []rapidEBCommitSchedule{
		{
			capacity: 2, subTopics: []string{topic0, topic1},
			burst1:      []rapidEBPublished{mk(topic0, "b1-0"), mk(topic1, "b1-1")},
			burst2:      []rapidEBPublished{mk(topic0, "b2-0")},
			saveOutcome: "ok",
			commitWin: []rapidEBPublished{
				mk(topic0, "c-0"), mk(nonMatch0, "c-x"), mk("rapid.not-a-host-topic", "c-y"), mk(topic1, "c-1"),
			},
		},
		{
			capacity: 1, subTopics: []string{topic0},
			burst2:      []rapidEBPublished{mk(topic0, "b2-0")},
			saveOutcome: "ok",
		},
		{
			capacity: 2, subTopics: []string{topic0},
			restored: true, delivered: 0, floor: 0, tailCount: 5,
			burst1:      []rapidEBPublished{mk(topic0, "b1-0")},
			burst2:      []rapidEBPublished{mk(topic0, "b2-0")},
			saveOutcome: "ok",
			commitWin:   []rapidEBPublished{mk(topic0, "c-0")},
		},
		{
			capacity: 2, subTopics: []string{topic0},
			restored: true, delivered: 1, floor: 4, head: true, tailCount: 1,
			burst2:      []rapidEBPublished{mk(topic0, "b2-0")},
			saveOutcome: "ok",
		},
		{
			capacity: 2, subTopics: []string{topic0},
			burst1:      []rapidEBPublished{mk(topic0, "b1-0")},
			burst2:      []rapidEBPublished{mk(topic0, "b2-0")},
			saveOutcome: "error",
		},
		{
			capacity: 1, subTopics: []string{topic0},
			restored: true, delivered: 0, floor: 0, tailCount: 3,
			burst1:      []rapidEBPublished{mk(topic0, "b1-0")},
			burst2:      []rapidEBPublished{mk(topic0, "b2-0")},
			saveOutcome: "error",
		},
		{
			capacity: 2, subTopics: []string{topic0},
			burst2:      []rapidEBPublished{mk(topic0, "b2-0")},
			saveOutcome: "error",
		},
	}
	for _, sch := range witnesses {
		check(t, sch)
	}

	rapid.Check(t, func(rt *rapid.T) {
		subTopics, nonMatch := rapidEBDrawTopics(rt, hostTopics)
		capacity := rapid.IntRange(1, 4).Draw(rt, "capacity")
		sch := rapidEBCommitSchedule{capacity: capacity, subTopics: subTopics}
		sch.restored = rapid.Bool().Draw(rt, "restored")
		if sch.restored {
			sch.delivered = rapid.Uint64Range(0, 4).Draw(rt, "delivered")
			floorDelta := rapid.IntRange(0, 3).Draw(rt, "floorDelta")
			sch.floor = sch.delivered + uint64(floorDelta)
			sch.head = floorDelta >= 2 && rapid.Bool().Draw(rt, "head")
			sch.tailCount = rapid.IntRange(0, capacity+3).Draw(rt, "tailCount")
		}
		n1 := rapid.IntRange(0, capacity+2).Draw(rt, "burst1N")
		for i := range n1 {
			sch.burst1 = append(sch.burst1, rapidEBDrawPublish(rt, fmt.Sprintf("b1-%d", i), subTopics, nonMatch))
		}
		// The first Save-phase event always matches so the commit drain persists.
		sch.burst2 = append(sch.burst2, rapidEBPublished{topic: subTopics[0], tag: "b2-0"})
		n2 := rapid.IntRange(0, capacity+2).Draw(rt, "burst2Extra")
		for i := range n2 {
			sch.burst2 = append(sch.burst2, rapidEBDrawPublish(rt, fmt.Sprintf("b2-%d", i+1), subTopics, nonMatch))
		}
		sch.saveOutcome = rapid.SampledFrom([]string{"ok", "ok", "ok", "error"}).Draw(rt, "saveOutcome")
		if sch.saveOutcome == "ok" {
			n3 := rapid.IntRange(0, capacity+3).Draw(rt, "commitWindowN")
			for i := range n3 {
				sch.commitWin = append(sch.commitWin, rapidEBDrawPublish(rt, fmt.Sprintf("c-%d", i), subTopics, nonMatch))
			}
		}
		check(rt, sch)
	})
	for _, name := range []string{
		"save-ok", "save-error", "cap-one", "cap-more", "restored", "fresh", "head",
		"restored-over-capacity", "restored-within-capacity",
		"commit-window-matching", "commit-window-nonmatching",
		"commit-window-overflow", "commit-window-no-overflow",
		"gap-returned", "no-gap-returned", "retry-gap", "retry-no-gap",
		"nonmatch-host", "nonhost", "commit",
	} {
		if hits[name] == 0 {
			t.Fatalf("commit-window generator missed branch %q: %v", name, hits)
		}
	}
}
