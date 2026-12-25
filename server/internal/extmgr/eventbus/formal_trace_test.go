package eventbus

// Formal trace refinement tests for the bounded EventBus TLA+ model
// (spec/formal/eventbus/EventBus.tla). Every scenario drives the real durable
// Bus and Store through deterministic gates: Store.Load and Store.Save barriers
// and a channel-driven NotifyFunc remove goroutine races so every projected
// checkpoint is byte-deterministic. The tests assert the modeled safety
// invariants after every checkpoint and cover every required_actions entry in
// spec/formal/eventbus/module.json.
//
// When PERSONA_EVENTBUS_TRACE_DIR is set (or EVENTBUS_EXPORT_FORMAL_TRACES=1),
// TestFormalTraceExport writes spec/formal/eventbus/traces/*.jsonl. The rapid
// refinement test writes traces only when PERSONA_EVENTBUS_RAPID_TRACE_DIR is
// set (or EVENTBUS_EXPORT_RAPID_TRACES=1) so deterministic re-exports stay
// byte-identical.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"
)

const (
	formalTraceEnv      = "PERSONA_EVENTBUS_TRACE_DIR"
	formalTraceRapidEnv = "PERSONA_EVENTBUS_RAPID_TRACE_DIR"
	formalTraceID       = "formal/eventbus"
	formalTraceExt      = "formal"
)

// formalTraceModeledActions mirrors required_actions in
// spec/formal/eventbus/module.json and the operators of Next in EventBus.tla.
var formalTraceModeledActions = []string{
	"SeedLegacySnapshot",
	"SubscribeStart",
	"PublishStarting",
	"StartupLoadRestore",
	"StartupDrainAndCommit",
	"StartupAbort",
	"PublishActive",
	"PromoteInflight",
	"NotifyAck",
	"NotifyRetry",
	"GuardOrStaleDrop",
	"DeliverGapStart",
	"DeliverGapAck",
	"SetGeneration",
	"Close",
	"Restart",
}

// formalTraceState is the JSON projection checked by the harness
// trace_validator.py. Ghost fields used only by the Go invariant assertions
// are omitted from JSON and work as wildcards in the TLA+ graph.
type formalTraceState struct {
	Phase          string `json:"phase"`
	Origin         string `json:"origin"`
	Capacity       int    `json:"capacity"`
	Restored       bool   `json:"restored"`
	StartLen       int    `json:"start_len"`
	StartDropped   int    `json:"start_dropped"`
	Pending        []int  `json:"pending"`
	Inflight       int    `json:"inflight"`
	Delivered      int    `json:"delivered"`
	Floor          int    `json:"floor"`
	GapFrom        int    `json:"gap_from"`
	GapTo          int    `json:"gap_to"`
	NextSeq        int    `json:"next_seq"`
	GapDelivTo     int    `json:"gap_deliv_to"`
	Gen            int    `json:"gen"`
	CurGen         int    `json:"cur_gen"`
	Activate       bool   `json:"activate"`
	StorePresent   bool   `json:"store_present"`
	StoreNext      int    `json:"store_next"`
	StoreDelivered int    `json:"store_delivered"`
	StoreFloor     int    `json:"store_floor"`
	StorePending   []int  `json:"store_pending"`

	LastAckGen int `json:"-"`
	DroppedSeq int `json:"-"`
}

type formalTraceCheckpoint struct {
	Scenario string           `json:"scenario"`
	Seq      int              `json:"seq"`
	Actions  []string         `json:"actions"`
	State    formalTraceState `json:"state"`
}

type formalTraceTB interface {
	Helper()
	Fatalf(format string, args ...any)
	Fatal(args ...any)
}

type formalTraceRecorder struct {
	scenario string
	seq      int
	f        *os.File
}

func (r *formalTraceRecorder) close() {
	if r.f != nil {
		_ = r.f.Close()
		r.f = nil
	}
}

func formalTraceDir(rapidExport bool) string {
	if rapidExport {
		if out := strings.TrimSpace(os.Getenv(formalTraceRapidEnv)); out != "" {
			return out
		}
		if os.Getenv("EVENTBUS_EXPORT_RAPID_TRACES") == "1" {
			return filepath.Join("..", "..", "..", "..", "spec", "formal", "eventbus", "traces")
		}
		return ""
	}
	if out := strings.TrimSpace(os.Getenv(formalTraceEnv)); out != "" {
		return out
	}
	if os.Getenv("EVENTBUS_EXPORT_FORMAL_TRACES") == "1" {
		return filepath.Join("..", "..", "..", "..", "spec", "formal", "eventbus", "traces")
	}
	return ""
}

func newFormalTraceRecorder(t formalTraceTB, dir, scenario string) *formalTraceRecorder {
	t.Helper()
	rec := &formalTraceRecorder{scenario: scenario}
	if dir == "" {
		return rec
	}
	if cleaner, ok := t.(interface{ Cleanup(func()) }); ok {
		cleaner.Cleanup(rec.close)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("trace dir: %v", err)
	}
	f, err := os.OpenFile(filepath.Join(dir, scenario+".jsonl"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatalf("trace open: %v", err)
	}
	rec.f = f
	return rec
}

func (r *formalTraceRecorder) emit(t formalTraceTB, actions []string, state formalTraceState) {
	t.Helper()
	if r.f == nil {
		return
	}
	if actions == nil {
		actions = []string{}
	}
	cp := formalTraceCheckpoint{Scenario: r.scenario, Seq: r.seq, Actions: actions, State: state}
	r.seq++
	raw, err := json.Marshal(cp)
	if err != nil {
		t.Fatalf("trace marshal: %v", err)
	}
	if _, err := r.f.Write(append(raw, '\n')); err != nil {
		t.Fatalf("trace write: %v", err)
	}
}

type formalTraceCoverage struct {
	actions map[string]int
}

func newFormalTraceCoverage() *formalTraceCoverage {
	return &formalTraceCoverage{actions: map[string]int{}}
}

func (c *formalTraceCoverage) record(t formalTraceTB, actions ...string) {
	t.Helper()
	for _, action := range actions {
		allowed := false
		for _, name := range formalTraceModeledActions {
			if action == name {
				allowed = true
				break
			}
		}
		if !allowed {
			t.Fatalf("action %q is not modeled in EventBus.tla", action)
		}
		c.actions[action]++
	}
}

func formalTraceAssertCoverage(t *testing.T, cov *formalTraceCoverage) {
	t.Helper()
	for _, action := range formalTraceModeledActions {
		if cov.actions[action] == 0 {
			t.Fatalf("modeled action %q was never exercised by the real eventbus code", action)
		}
	}
}

// formalTraceStore wraps the real MemoryStore with optional Load/Save gates
// and a Save notification channel. No store rule is faked.
type formalTraceStore struct {
	inner  *MemoryStore
	mu     sync.Mutex
	onLoad func(context.Context) error
	onSave func(context.Context, Subscription) error
	saveCh chan struct{}
	loads  int
	saves  int
}

func newFormalTraceStore() *formalTraceStore {
	return &formalTraceStore{inner: NewMemoryStore(), saveCh: make(chan struct{}, 256)}
}

func (s *formalTraceStore) Load(ctx context.Context) ([]Subscription, error) {
	s.mu.Lock()
	s.loads++
	hook := s.onLoad
	s.mu.Unlock()
	if hook != nil {
		if err := hook(ctx); err != nil {
			return nil, err
		}
	}
	return s.inner.Load(ctx)
}

func (s *formalTraceStore) Save(ctx context.Context, sub Subscription) error {
	s.mu.Lock()
	hook := s.onSave
	s.mu.Unlock()
	if hook != nil {
		if err := hook(ctx, sub); err != nil {
			return err
		}
	}
	if err := s.inner.Save(ctx, sub); err != nil {
		return err
	}
	s.mu.Lock()
	s.saves++
	s.mu.Unlock()
	s.saveCh <- struct{}{}
	return nil
}

func (s *formalTraceStore) Delete(ctx context.Context, id string) error {
	return s.inner.Delete(ctx, id)
}

func (s *formalTraceStore) setLoadHook(fn func(context.Context) error) {
	s.mu.Lock()
	s.onLoad = fn
	s.mu.Unlock()
}

func (s *formalTraceStore) setSaveHook(fn func(context.Context, Subscription) error) {
	s.mu.Lock()
	s.onSave = fn
	s.mu.Unlock()
}

func (s *formalTraceStore) drainSaves() {
	for {
		select {
		case <-s.saveCh:
		default:
			return
		}
	}
}

func (s *formalTraceStore) waitSave(t formalTraceTB) {
	t.Helper()
	select {
	case <-s.saveCh:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for Store.Save")
	}
}

func (s *formalTraceStore) seed(t formalTraceTB, sub Subscription) {
	t.Helper()
	if err := s.inner.Save(context.Background(), sub); err != nil {
		t.Fatalf("seed store: %v", err)
	}
	s.drainSaves()
}

type formalTraceCall struct {
	event  string
	params map[string]any
	reply  chan error
}

func (c formalTraceCall) paramInt(key string) int {
	switch v := c.params[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	}
	return 0
}

type formalTraceGate struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func newFormalTraceGate() *formalTraceGate {
	return &formalTraceGate{entered: make(chan struct{}, 1), release: make(chan struct{})}
}

func (g *formalTraceGate) hook(ctx context.Context) error {
	select {
	case g.entered <- struct{}{}:
	default:
	}
	select {
	case <-g.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *formalTraceGate) open() {
	g.once.Do(func() { close(g.release) })
}

func (g *formalTraceGate) waitEntered(t formalTraceTB) {
	t.Helper()
	select {
	case <-g.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for gate")
	}
}

type formalTraceDriver struct {
	t        formalTraceTB
	scenario string
	rec      *formalTraceRecorder
	coverage *formalTraceCoverage
	id       string
	topic    string
	store    *formalTraceStore
	bus      *Bus
	calls    chan formalTraceCall
	genMu    sync.Mutex
	curGen   int
	guardMu  sync.Mutex
	guardErr error
	activate bool
	origin   string
	gapDeliv int
	lastAck  int
	dropped  int
}

func newFormalTraceDriver(t formalTraceTB, scenario string, cov *formalTraceCoverage, dir string) *formalTraceDriver {
	t.Helper()
	d := &formalTraceDriver{
		t: t, scenario: scenario, coverage: cov,
		id: formalTraceID, topic: HostTopics()[0],
		store:  newFormalTraceStore(),
		calls:  make(chan formalTraceCall, 16),
		curGen: 1, origin: "fresh",
	}
	d.rec = newFormalTraceRecorder(t, dir, scenario)
	st := d.state()
	d.assertInvariants("init", st)
	d.rec.emit(t, nil, st)
	return d
}

func (d *formalTraceDriver) curGenValue() uint64 {
	d.genMu.Lock()
	defer d.genMu.Unlock()
	return uint64(d.curGen)
}

func (d *formalTraceDriver) setGen(n int) {
	d.genMu.Lock()
	d.curGen = n
	d.genMu.Unlock()
}

func (d *formalTraceDriver) guardValue(string) error {
	d.guardMu.Lock()
	defer d.guardMu.Unlock()
	return d.guardErr
}

func (d *formalTraceDriver) setGuard(err error) {
	d.guardMu.Lock()
	d.guardErr = err
	d.guardMu.Unlock()
}

func (d *formalTraceDriver) notify(ctx context.Context, event string, params map[string]any) error {
	cp := make(map[string]any, len(params))
	for k, v := range params {
		cp[k] = v
	}
	reply := make(chan error, 1)
	select {
	case d.calls <- formalTraceCall{event: event, params: cp, reply: reply}:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-reply:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (d *formalTraceDriver) subscriber(capacity int) Subscriber {
	cfg := NewSubscriber(d.id, formalTraceExt, []string{d.topic}, d.notify).
		WithDurable().WithQueue(capacity).
		WithGeneration(d.curGenValue).
		WithGuard(d.guardValue)
	if d.activate {
		cfg = cfg.WithActivate(func(context.Context) error { return nil })
	}
	return cfg
}

func (d *formalTraceDriver) newBus(store Store) *Bus {
	d.bus = New(store)
	return d.bus
}

func (d *formalTraceDriver) startSubscribeAsync(capacity int) <-chan error {
	ch := make(chan error, 1)
	go func() {
		ch <- d.bus.Subscribe(context.Background(), d.subscriber(capacity))
	}()
	return ch
}

func (d *formalTraceDriver) subscribeSync(capacity int) error {
	return d.bus.Subscribe(context.Background(), d.subscriber(capacity))
}

func (d *formalTraceDriver) nextCall() formalTraceCall {
	d.t.Helper()
	select {
	case c := <-d.calls:
		if c.event == "event.gap" {
			d.gapDeliv = c.paramInt("to")
		} else {
			d.gapDeliv = 0
		}
		return c
	case <-time.After(10 * time.Second):
		d.t.Fatalf("%s: timed out waiting for NotifyFunc", d.scenario)
		return formalTraceCall{}
	}
}

func (d *formalTraceDriver) reply(c formalTraceCall, err error) {
	c.reply <- err
}

func (d *formalTraceDriver) waitErr(ch <-chan error) error {
	d.t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(10 * time.Second):
		d.t.Fatalf("%s: timed out waiting for Subscribe", d.scenario)
		return nil
	}
}

func (d *formalTraceDriver) pendingSeqs(seqs []Record) []int {
	out := make([]int, 0, len(seqs))
	for _, r := range seqs {
		out = append(out, int(r.seq))
	}
	return out
}

// state projects the real bus, starting subscription and store snapshot into
// the closed TLA state vocabulary.
func (d *formalTraceDriver) state() formalTraceState {
	st := formalTraceState{
		Phase: "idle", Origin: d.origin,
		Pending: []int{}, StorePending: []int{},
		GapDelivTo: d.gapDeliv, CurGen: d.curGen, Activate: d.activate,
		LastAckGen: d.lastAck, DroppedSeq: d.dropped,
	}
	d.genMu.Lock()
	st.CurGen = d.curGen
	d.genMu.Unlock()
	if saved, ok := d.store.inner.state(d.id); ok {
		st.StorePresent = true
		st.StoreNext = int(saved.nextSeq)
		st.StoreDelivered = int(saved.delivered)
		st.StoreFloor = int(saved.floor)
		st.StorePending = d.pendingSeqs(saved.pending)
	}
	if d.bus == nil {
		return st
	}
	d.bus.mu.Lock()
	closed := d.bus.closed
	s := d.bus.subs[d.id]
	starting := d.bus.starting[d.id]
	d.bus.mu.Unlock()
	if s == nil && starting != nil {
		starting.mu.Lock()
		st.StartLen = len(starting.buffered)
		st.StartDropped = starting.dropped
		s = starting.s
		starting.mu.Unlock()
		st.Phase = "starting"
	} else if s != nil {
		if closed {
			st.Phase = "closed"
		} else {
			st.Phase = "active"
		}
	}
	if s == nil {
		return st
	}
	st.Capacity = s.capacity
	s.mu.Lock()
	st.Restored = st.Phase == "starting" && s.nextSeq > 0
	st.Pending = d.pendingSeqs(s.pending)
	if s.inflight != nil {
		st.Inflight = int(s.inflight.seq)
	}
	st.Delivered = int(s.delivered)
	st.Floor = int(s.floor)
	if s.gap != nil {
		st.GapFrom = int(s.gap.from)
		st.GapTo = int(s.gap.to)
	}
	st.NextSeq = int(s.nextSeq)
	st.Gen = int(s.gen)
	s.mu.Unlock()
	return st
}

func formalTraceContains(seqs []int, v int) bool {
	for _, x := range seqs {
		if x == v {
			return true
		}
	}
	return false
}

func (d *formalTraceDriver) assertInvariants(step string, st formalTraceState) {
	d.t.Helper()
	fail := func(format string, args ...any) {
		d.t.Fatalf("%s: %s: %s", d.scenario, step, fmt.Sprintf(format, args...))
	}
	// I1_QueueCapacityBound
	if st.Capacity < 0 || st.Capacity > 2 {
		fail("I1 capacity=%d out of range", st.Capacity)
	}
	inQueue := len(st.Pending)
	if st.Inflight != 0 {
		inQueue++
	}
	if inQueue > st.Capacity {
		fail("I1 queue len=%d exceeds capacity=%d", inQueue, st.Capacity)
	}
	if st.StartLen < 0 || st.StartLen > st.Capacity || st.StartLen > 2 {
		fail("I1 start_len=%d exceeds capacity=%d", st.StartLen, st.Capacity)
	}
	if st.StartDropped < 0 {
		fail("I1 start_dropped=%d", st.StartDropped)
	}
	// I2_SeqOrderAndMonotonicity
	seqBound := 0
	if st.NextSeq > 0 {
		seqBound = st.NextSeq - 1
	}
	if st.NextSeq < 0 || st.NextSeq > 6 {
		fail("I2 next_seq=%d out of bounds", st.NextSeq)
	}
	if st.Delivered < 0 || st.Delivered > seqBound {
		fail("I2 delivered=%d exceeds bound=%d", st.Delivered, seqBound)
	}
	if st.Floor < 0 || st.Floor > seqBound {
		fail("I2 floor=%d exceeds bound=%d", st.Floor, seqBound)
	}
	for i, seq := range st.Pending {
		if seq < 1 || seq > seqBound {
			fail("I2 pending[%d]=%d out of 1..%d", i, seq, seqBound)
		}
		if i > 0 && seq <= st.Pending[i-1] {
			fail("I2 pending not strictly increasing at %d: %v", i, st.Pending)
		}
		if seq <= st.Delivered {
			fail("I2 pending seq=%d <= delivered=%d", seq, st.Delivered)
		}
	}
	if st.Inflight != 0 {
		if st.Inflight < 1 || st.Inflight > seqBound {
			fail("I2 inflight=%d out of bounds 1..%d", st.Inflight, seqBound)
		}
		if st.Inflight <= st.Delivered {
			fail("I2 inflight=%d <= delivered=%d", st.Inflight, st.Delivered)
		}
		if len(st.Pending) > 0 && st.Inflight >= st.Pending[0] {
			fail("I2 inflight=%d >= pending head=%d", st.Inflight, st.Pending[0])
		}
	}
	// I3_InflightProtectedFromOverflow: overflow never drops or overlaps the
	// in-flight head, so a gap can never start at or below it.
	if st.Inflight != 0 && st.GapFrom != 0 && st.GapFrom <= st.Inflight {
		fail("I3 gap_from=%d <= inflight=%d", st.GapFrom, st.Inflight)
	}
	// I4_GapConsistency
	hasGap := st.GapFrom != 0
	if hasGap != (st.GapTo != 0) {
		fail("I4 gap presence mismatch from=%d to=%d", st.GapFrom, st.GapTo)
	}
	gapCovered := func(s int) bool {
		return hasGap && st.GapFrom <= s && s <= st.GapTo
	}
	missing := func(s int) bool {
		return s > st.Delivered && !formalTraceContains(st.Pending, s) && s != st.Inflight
	}
	if hasGap {
		if st.GapFrom < 1 || st.GapTo < 1 || st.GapFrom > st.GapTo || st.GapTo != st.Floor || st.GapFrom <= st.Delivered {
			fail("I4 bad gap %d..%d floor=%d delivered=%d", st.GapFrom, st.GapTo, st.Floor, st.Delivered)
		}
		for s := 1; s <= st.Floor; s++ {
			if missing(s) && !gapCovered(s) {
				fail("I4 sequence %d missing from gap %d..%d", s, st.GapFrom, st.GapTo)
			}
		}
		for _, seq := range st.Pending {
			if gapCovered(seq) {
				fail("I4 pending seq=%d overlaps gap %d..%d", seq, st.GapFrom, st.GapTo)
			}
		}
		if st.Inflight != 0 && gapCovered(st.Inflight) {
			fail("I4 inflight seq=%d overlaps gap %d..%d", st.Inflight, st.GapFrom, st.GapTo)
		}
	} else {
		for s := 1; s <= st.Floor; s++ {
			if missing(s) {
				fail("I4 no gap but sequence %d missing up to floor=%d", s, st.Floor)
			}
		}
	}
	// I5_GenerationFence
	if st.LastAckGen != 0 && st.LastAckGen != st.Gen {
		fail("I5 last_ack_gen=%d != gen=%d", st.LastAckGen, st.Gen)
	}
	if st.DroppedSeq > st.Delivered {
		fail("I5 dropped_seq=%d > delivered=%d", st.DroppedSeq, st.Delivered)
	}
	// I6_PersistedMonotonicityAndRecovery
	durablePending := append([]int{}, st.Pending...)
	if st.Inflight != 0 {
		durablePending = append([]int{st.Inflight}, durablePending...)
	}
	if st.Phase == "active" || st.Phase == "closed" {
		if !st.StorePresent || st.StoreNext != st.NextSeq || st.StoreDelivered != st.Delivered ||
			st.StoreFloor != st.Floor || !formalTraceEqualInts(st.StorePending, durablePending) {
			fail("I6 store snapshot mismatch: store=(%v %d %d %d %v) current=(%d %d %d %v)",
				st.StorePresent, st.StoreNext, st.StoreDelivered, st.StoreFloor, st.StorePending,
				st.NextSeq, st.Delivered, st.Floor, durablePending)
		}
	}
	for s := 1; s <= seqBound; s++ {
		accounted := s <= st.Delivered || s == st.Inflight ||
			formalTraceContains(st.Pending, s) || gapCovered(s)
		if !accounted {
			fail("I6 sequence %d unaccounted up to next_seq=%d", s, st.NextSeq)
		}
	}
}

func formalTraceEqualInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (d *formalTraceDriver) checkpoint(actions []string, st formalTraceState) {
	d.t.Helper()
	d.coverage.record(d.t, actions...)
	d.assertInvariants(fmt.Sprintf("after %v", actions), st)
	d.rec.emit(d.t, actions, st)
}

func (d *formalTraceDriver) closeBus() {
	if d.bus != nil {
		d.bus.Close()
	}
}

// ---- deterministic real-code scenarios -------------------------------------

func formalTraceScenarioStartupOverflow(t *testing.T, cov *formalTraceCoverage, dir string) {
	d := newFormalTraceDriver(t, "startup_overflow_drain_and_restart", cov, dir)
	d.newBus(d.store)
	loadGate := newFormalTraceGate()
	d.store.setLoadHook(loadGate.hook)
	subCh := d.startSubscribeAsync(2)
	loadGate.waitEntered(t)
	d.checkpoint([]string{"SubscribeStart"}, d.state())
	for i := 0; i < 3; i++ {
		d.bus.Publish(d.topic, map[string]any{"tag": fmt.Sprintf("s%d", i)})
		d.checkpoint([]string{"PublishStarting"}, d.state())
	}
	st := d.state()
	if st.StartLen != 2 || st.StartDropped != 1 {
		t.Fatalf("startup buffer = len %d dropped %d, want 2 and 1", st.StartLen, st.StartDropped)
	}
	d.store.setLoadHook(nil)
	loadGate.open()
	call := d.nextCall()
	if call.event != "event.gap" || call.paramInt("from") != 1 || call.paramInt("to") != 1 {
		t.Fatalf("first delivery = %s %v, want event.gap 1..1", call.event, call.params)
	}
	var gap *GapError
	if err := d.waitErr(subCh); !errors.Is(err, ErrGap) || !errors.As(err, &gap) || gap.From() != 1 || gap.To() != 1 {
		t.Fatalf("Subscribe error = %v, want ErrGap 1..1", err)
	}
	d.origin = "startup_overflow"
	st = d.state()
	d.checkpoint([]string{"StartupLoadRestore", "StartupDrainAndCommit", "DeliverGapStart"}, st)
	d.reply(call, nil)
	next := d.nextCall()
	if next.event != "event."+d.topic || next.params["tag"] != "s1" {
		t.Fatalf("next delivery = %s %v, want event for s1", next.event, next.params)
	}
	d.checkpoint([]string{"DeliverGapAck", "PromoteInflight"}, d.state())
	d.reply(next, nil)
	next = d.nextCall()
	if next.event != "event."+d.topic || next.params["tag"] != "s2" {
		t.Fatalf("next delivery = %s %v, want event for s2", next.event, next.params)
	}
	d.lastAck = 1
	d.checkpoint([]string{"NotifyAck", "PromoteInflight"}, d.state())
	d.store.drainSaves()
	d.reply(next, nil)
	d.store.waitSave(t)
	d.lastAck = 1
	d.checkpoint([]string{"NotifyAck"}, d.state())
	d.closeBus()
	d.checkpoint([]string{"Close"}, d.state())

	d.origin = "restarted"
	d.lastAck = 0
	d.dropped = 0
	d.newBus(d.store)
	if err := d.subscribeSync(2); err != nil {
		t.Fatalf("restart Subscribe error = %v", err)
	}
	d.checkpoint([]string{"Restart"}, d.state())
	d.closeBus()
}

func formalTraceScenarioStartupAbort(t *testing.T, cov *formalTraceCoverage, dir string) {
	d := newFormalTraceDriver(t, "startup_abort_and_resubscribe", cov, dir)
	d.newBus(d.store)
	loadGate := newFormalTraceGate()
	failFirst := true
	loadErr := errors.New("formal: load failure")
	d.store.setLoadHook(func(ctx context.Context) error {
		if !failFirst {
			return nil
		}
		failFirst = false
		if err := loadGate.hook(ctx); err != nil {
			return err
		}
		return loadErr
	})
	subCh := d.startSubscribeAsync(2)
	loadGate.waitEntered(t)
	d.checkpoint([]string{"SubscribeStart"}, d.state())
	d.bus.Publish(d.topic, map[string]any{"tag": "buffered"})
	d.checkpoint([]string{"PublishStarting"}, d.state())
	loadGate.open()
	if err := d.waitErr(subCh); !errors.Is(err, loadErr) {
		t.Fatalf("Subscribe error = %v, want %v", err, loadErr)
	}
	d.checkpoint([]string{"StartupAbort"}, d.state())
	d.store.setLoadHook(nil)
	if err := d.subscribeSync(1); err != nil {
		t.Fatalf("resubscribe error = %v", err)
	}
	d.checkpoint([]string{"SubscribeStart", "StartupLoadRestore", "StartupDrainAndCommit"}, d.state())
	d.bus.Publish(d.topic, map[string]any{"tag": "after"})
	call := d.nextCall()
	if call.event != "event."+d.topic || call.params["tag"] != "after" {
		t.Fatalf("delivery = %s %v, want event after", call.event, call.params)
	}
	d.checkpoint([]string{"PublishActive", "PromoteInflight"}, d.state())
	d.store.drainSaves()
	d.reply(call, nil)
	d.store.waitSave(t)
	d.lastAck = 1
	d.checkpoint([]string{"NotifyAck"}, d.state())
	d.closeBus()
	d.checkpoint([]string{"Close"}, d.state())
}

func formalTraceScenarioCapacityShrink(t *testing.T, cov *formalTraceCoverage, dir string) {
	d := newFormalTraceDriver(t, "capacity_shrink_restore", cov, dir)
	d.newBus(d.store)
	seed := Subscription{
		id: d.id, extension: formalTraceExt, topics: []string{d.topic}, durable: true,
		nextSeq: 4, delivered: 0, floor: 0,
		pending: []Record{
			{seq: 1, topic: d.topic, payload: json.RawMessage(`{"tag":"r1"}`), at: time.Unix(1, 0).UTC()},
			{seq: 2, topic: d.topic, payload: json.RawMessage(`{"tag":"r2"}`), at: time.Unix(2, 0).UTC()},
			{seq: 3, topic: d.topic, payload: json.RawMessage(`{"tag":"r3"}`), at: time.Unix(3, 0).UTC()},
		},
	}
	d.store.seed(t, seed)
	d.checkpoint([]string{"SeedLegacySnapshot"}, d.state())
	saveGate := newFormalTraceGate()
	firstSave := true
	d.store.setSaveHook(func(ctx context.Context, _ Subscription) error {
		if !firstSave {
			return nil
		}
		firstSave = false
		return saveGate.hook(ctx)
	})
	subCh := d.startSubscribeAsync(2)
	saveGate.waitEntered(t)
	d.checkpoint([]string{"SubscribeStart", "StartupLoadRestore"}, d.state())
	d.store.setSaveHook(nil)
	saveGate.open()
	var gap *GapError
	if err := d.waitErr(subCh); !errors.Is(err, ErrGap) || !errors.As(err, &gap) || gap.From() != 1 || gap.To() != 1 {
		t.Fatalf("Subscribe error = %v, want ErrGap 1..1", err)
	}
	call := d.nextCall()
	if call.event != "event.gap" || call.paramInt("from") != 1 || call.paramInt("to") != 1 {
		t.Fatalf("first delivery = %s %v, want event.gap 1..1", call.event, call.params)
	}
	d.checkpoint([]string{"StartupDrainAndCommit", "DeliverGapStart"}, d.state())
	d.reply(call, nil)
	next := d.nextCall()
	if next.event != "event."+d.topic || next.params["tag"] != "r2" {
		t.Fatalf("next delivery = %s %v, want event r2", next.event, next.params)
	}
	d.checkpoint([]string{"DeliverGapAck", "PromoteInflight"}, d.state())
	d.reply(next, nil)
	next = d.nextCall()
	if next.event != "event."+d.topic || next.params["tag"] != "r3" {
		t.Fatalf("next delivery = %s %v, want event r3", next.event, next.params)
	}
	d.lastAck = 1
	d.checkpoint([]string{"NotifyAck", "PromoteInflight"}, d.state())
	d.store.drainSaves()
	d.reply(next, nil)
	d.store.waitSave(t)
	d.lastAck = 1
	d.checkpoint([]string{"NotifyAck"}, d.state())
	d.closeBus()
	d.checkpoint([]string{"Close"}, d.state())
}

type formalTraceScenario struct {
	name string
	run  func(*testing.T, *formalTraceCoverage, string)
}

func formalTraceScenarios() []formalTraceScenario {
	return []formalTraceScenario{
		{"startup_overflow_drain_and_restart", formalTraceScenarioStartupOverflow},
		{"startup_abort_and_resubscribe", formalTraceScenarioStartupAbort},
		{"capacity_shrink_restore", formalTraceScenarioCapacityShrink},
		{"inflight_protected_capacity_one_retry_gap", formalTraceScenarioInflightCapacityOne},
		{"partial_gap_ack_widened_tail", formalTraceScenarioPartialGapAck},
		{"generation_fence_and_guard_drop", formalTraceScenarioGenerationAndGuard},
		{"mid_notify_generation_change", formalTraceScenarioMidNotifyGenerationChange},
		{"restart_head_before_gap", formalTraceScenarioRestartHeadBeforeGap},
	}
}

// TestFormalTraceExport drives deterministic real-Bus scenarios through
// MemoryStore with barrier-controlled Load/Save/NotifyFunc hooks and records
// JSONL checkpoints when PERSONA_EVENTBUS_TRACE_DIR is set (or
// EVENTBUS_EXPORT_FORMAL_TRACES=1). The runner always asserts the modeled
// invariants and 100% required_actions coverage in memory.
func TestFormalTraceExport(t *testing.T) {
	dir := formalTraceDir(false)
	cov := newFormalTraceCoverage()
	for _, scenario := range formalTraceScenarios() {
		t.Run(scenario.name, func(t *testing.T) {
			scenario.run(t, cov, dir)
		})
	}
	formalTraceAssertCoverage(t, cov)
}

func formalTraceScenarioInflightCapacityOne(t *testing.T, cov *formalTraceCoverage, dir string) {
	d := newFormalTraceDriver(t, "inflight_protected_capacity_one_retry_gap", cov, dir)
	d.newBus(d.store)
	if err := d.subscribeSync(1); err != nil {
		t.Fatalf("Subscribe error = %v", err)
	}
	d.checkpoint([]string{"SubscribeStart", "StartupLoadRestore", "StartupDrainAndCommit"}, d.state())
	d.bus.Publish(d.topic, map[string]any{"tag": "e1"})
	first := d.nextCall()
	if first.event != "event."+d.topic || first.params["tag"] != "e1" {
		t.Fatalf("delivery = %s %v, want event e1", first.event, first.params)
	}
	d.checkpoint([]string{"PublishActive", "PromoteInflight"}, d.state())
	// capacity 1 with an in-flight head: the newly published event overflows.
	d.bus.Publish(d.topic, map[string]any{"tag": "e2"})
	d.checkpoint([]string{"PublishActive"}, d.state())
	st := d.state()
	if st.Inflight != 1 || len(st.Pending) != 0 || st.Floor != 2 || st.GapFrom != 2 || st.GapTo != 2 || st.NextSeq != 3 {
		t.Fatalf("capacity-1 overflow state = %+v", st)
	}
	transient := errors.New("formal: transient notify failure")
	d.reply(first, transient)
	retry := d.nextCall()
	if retry.event != "event."+d.topic || retry.params["tag"] != "e1" {
		t.Fatalf("retry delivery = %s %v, want same in-flight e1", retry.event, retry.params)
	}
	d.checkpoint([]string{"NotifyRetry"}, d.state())
	d.reply(retry, nil)
	gapCall := d.nextCall()
	if gapCall.event != "event.gap" || gapCall.paramInt("from") != 2 || gapCall.paramInt("to") != 2 {
		t.Fatalf("gap delivery = %s %v, want event.gap 2..2", gapCall.event, gapCall.params)
	}
	d.lastAck = 1
	d.checkpoint([]string{"NotifyAck", "DeliverGapStart"}, d.state())
	d.store.drainSaves()
	d.reply(gapCall, nil)
	d.store.waitSave(t)
	d.gapDeliv = 0
	d.checkpoint([]string{"DeliverGapAck"}, d.state())
	d.closeBus()
	d.checkpoint([]string{"Close"}, d.state())
}

func formalTraceScenarioPartialGapAck(t *testing.T, cov *formalTraceCoverage, dir string) {
	d := newFormalTraceDriver(t, "partial_gap_ack_widened_tail", cov, dir)
	d.newBus(d.store)
	if err := d.subscribeSync(2); err != nil {
		t.Fatalf("Subscribe error = %v", err)
	}
	d.checkpoint([]string{"SubscribeStart", "StartupLoadRestore", "StartupDrainAndCommit"}, d.state())
	d.bus.Publish(d.topic, map[string]any{"tag": "e1"})
	call := d.nextCall()
	if call.event != "event."+d.topic || call.params["tag"] != "e1" {
		t.Fatalf("delivery = %s %v, want event e1", call.event, call.params)
	}
	d.checkpoint([]string{"PublishActive", "PromoteInflight"}, d.state())
	d.bus.Publish(d.topic, map[string]any{"tag": "e2"})
	d.checkpoint([]string{"PublishActive"}, d.state())
	d.bus.Publish(d.topic, map[string]any{"tag": "e3"})
	d.checkpoint([]string{"PublishActive"}, d.state())
	st := d.state()
	if st.Floor != 2 || st.GapFrom != 2 || st.GapTo != 2 || len(st.Pending) != 1 || st.Pending[0] != 3 {
		t.Fatalf("pre-gap state = %+v", st)
	}
	d.reply(call, nil)
	firstGap := d.nextCall()
	if firstGap.event != "event.gap" || firstGap.paramInt("from") != 2 || firstGap.paramInt("to") != 2 {
		t.Fatalf("first gap = %s %v, want event.gap 2..2", firstGap.event, firstGap.params)
	}
	d.lastAck = 1
	d.checkpoint([]string{"NotifyAck", "DeliverGapStart"}, d.state())
	d.bus.Publish(d.topic, map[string]any{"tag": "e4"})
	d.checkpoint([]string{"PublishActive"}, d.state())
	d.bus.Publish(d.topic, map[string]any{"tag": "e5"})
	d.checkpoint([]string{"PublishActive"}, d.state())
	st = d.state()
	if st.GapFrom != 2 || st.GapTo != 3 || st.GapDelivTo != 2 || len(st.Pending) != 2 || st.Pending[0] != 4 || st.Pending[1] != 5 {
		t.Fatalf("widened gap state = %+v", st)
	}
	d.reply(firstGap, nil)
	secondGap := d.nextCall()
	if secondGap.event != "event.gap" || secondGap.paramInt("from") != 3 || secondGap.paramInt("to") != 3 {
		t.Fatalf("second gap = %s %v, want event.gap 3..3", secondGap.event, secondGap.params)
	}
	d.checkpoint([]string{"DeliverGapAck", "DeliverGapStart"}, d.state())
	st = d.state()
	if st.Delivered != 2 || st.Floor != 3 || st.GapFrom != 3 || st.GapTo != 3 || st.GapDelivTo != 3 {
		t.Fatalf("partial ack state = %+v", st)
	}
	d.reply(secondGap, nil)
	call4 := d.nextCall()
	if call4.event != "event."+d.topic || call4.params["tag"] != "e4" {
		t.Fatalf("delivery = %s %v, want event e4", call4.event, call4.params)
	}
	d.checkpoint([]string{"DeliverGapAck", "PromoteInflight"}, d.state())
	d.reply(call4, nil)
	call5 := d.nextCall()
	if call5.event != "event."+d.topic || call5.params["tag"] != "e5" {
		t.Fatalf("delivery = %s %v, want event e5", call5.event, call5.params)
	}
	d.lastAck = 1
	d.checkpoint([]string{"NotifyAck", "PromoteInflight"}, d.state())
	d.store.drainSaves()
	d.reply(call5, nil)
	d.store.waitSave(t)
	d.lastAck = 1
	d.checkpoint([]string{"NotifyAck"}, d.state())
	d.closeBus()
	d.checkpoint([]string{"Close"}, d.state())
}

func formalTraceScenarioGenerationAndGuard(t *testing.T, cov *formalTraceCoverage, dir string) {
	d := newFormalTraceDriver(t, "generation_fence_and_guard_drop", cov, dir)
	d.newBus(d.store)
	if err := d.subscribeSync(2); err != nil {
		t.Fatalf("Subscribe error = %v", err)
	}
	d.checkpoint([]string{"SubscribeStart", "StartupLoadRestore", "StartupDrainAndCommit"}, d.state())
	d.bus.Publish(d.topic, map[string]any{"tag": "e1"})
	call := d.nextCall()
	if call.event != "event."+d.topic || call.params["tag"] != "e1" {
		t.Fatalf("delivery = %s %v, want event e1", call.event, call.params)
	}
	d.checkpoint([]string{"PublishActive", "PromoteInflight"}, d.state())
	d.store.drainSaves()
	d.reply(call, nil)
	d.store.waitSave(t)
	d.lastAck = 1
	d.checkpoint([]string{"NotifyAck"}, d.state())

	d.setGen(2)
	d.checkpoint([]string{"SetGeneration"}, d.state())
	d.store.drainSaves()
	d.bus.Publish(d.topic, map[string]any{"tag": "e2-stale"})
	d.store.waitSave(t)
	d.store.waitSave(t)
	d.dropped = 2
	d.checkpoint([]string{"PublishActive", "GuardOrStaleDrop"}, d.state())
	st := d.state()
	if st.Delivered != 2 || st.DroppedSeq != 2 || st.Inflight != 0 || st.Gen != 1 || st.CurGen != 2 {
		t.Fatalf("stale generation drop state = %+v", st)
	}

	d.setGuard(ErrRevoked)
	d.store.drainSaves()
	d.bus.Publish(d.topic, map[string]any{"tag": "e3-revoked"})
	d.store.waitSave(t)
	d.store.waitSave(t)
	d.dropped = 3
	d.checkpoint([]string{"PublishActive", "GuardOrStaleDrop"}, d.state())
	st = d.state()
	if st.Delivered != 3 || st.DroppedSeq != 3 || st.Inflight != 0 || len(st.Pending) != 0 {
		t.Fatalf("revoked guard drop state = %+v", st)
	}
	d.setGuard(nil)
	d.closeBus()
	d.checkpoint([]string{"Close"}, d.state())
}

func formalTraceScenarioMidNotifyGenerationChange(t *testing.T, cov *formalTraceCoverage, dir string) {
	d := newFormalTraceDriver(t, "mid_notify_generation_change", cov, dir)
	d.newBus(d.store)
	if err := d.subscribeSync(2); err != nil {
		t.Fatalf("Subscribe error = %v", err)
	}
	d.checkpoint([]string{"SubscribeStart", "StartupLoadRestore", "StartupDrainAndCommit"}, d.state())
	d.bus.Publish(d.topic, map[string]any{"tag": "e1"})
	call := d.nextCall()
	if call.event != "event."+d.topic || call.params["tag"] != "e1" {
		t.Fatalf("delivery = %s %v, want event e1", call.event, call.params)
	}
	st := d.state()
	if st.Inflight != 1 || st.Gen != 1 || st.CurGen != 1 {
		t.Fatalf("first dispatch state = %+v", st)
	}
	d.checkpoint([]string{"PublishActive", "PromoteInflight"}, st)

	// SetGeneration while notify is in flight: ack commits under the
	// dispatch-adopted generation 1, not the new current generation 2.
	d.setGen(2)
	d.checkpoint([]string{"SetGeneration"}, d.state())
	d.store.drainSaves()
	d.reply(call, nil)
	d.store.waitSave(t)
	d.lastAck = 1
	d.checkpoint([]string{"NotifyAck"}, d.state())
	st = d.state()
	if st.Delivered != 1 || st.Gen != 1 || st.CurGen != 2 || st.Inflight != 0 {
		t.Fatalf("ack after mid-notify generation change state = %+v", st)
	}

	// Restore the generation callback to the bound generation so the next
	// event can be dispatched for a retry attempt.
	d.setGen(1)
	d.checkpoint([]string{"SetGeneration"}, d.state())
	d.bus.Publish(d.topic, map[string]any{"tag": "e2"})
	call = d.nextCall()
	if call.event != "event."+d.topic || call.params["tag"] != "e2" {
		t.Fatalf("delivery = %s %v, want event e2", call.event, call.params)
	}
	st = d.state()
	if st.Inflight != 2 || st.Gen != 1 || st.CurGen != 1 {
		t.Fatalf("second dispatch state = %+v", st)
	}
	d.checkpoint([]string{"PublishActive", "PromoteInflight"}, st)

	transient := errors.New("formal: transient notify failure")
	d.reply(call, transient)
	retry := d.nextCall()
	if retry.event != "event."+d.topic || retry.params["tag"] != "e2" {
		t.Fatalf("retry delivery = %s %v, want event e2", retry.event, retry.params)
	}
	d.checkpoint([]string{"NotifyRetry"}, d.state())
	st = d.state()
	if st.Inflight != 2 || st.Gen != 1 || st.CurGen != 1 {
		t.Fatalf("retry dispatch state = %+v", st)
	}

	// SetGeneration while the retry notify is in flight; the next retry
	// dispatch sees bound gen 1 != current gen 2 and drops the event.
	d.setGen(2)
	d.checkpoint([]string{"SetGeneration"}, d.state())
	d.store.drainSaves()
	d.reply(retry, transient)
	d.store.waitSave(t)
	d.dropped = 2
	d.checkpoint([]string{"GuardOrStaleDrop"}, d.state())
	st = d.state()
	if st.Inflight != 0 || st.Delivered != 2 || st.DroppedSeq != 2 || st.Gen != 1 || st.CurGen != 2 {
		t.Fatalf("retry-then-stale-drop state = %+v", st)
	}
	d.closeBus()
	d.checkpoint([]string{"Close"}, d.state())
}

func formalTraceScenarioRestartHeadBeforeGap(t *testing.T, cov *formalTraceCoverage, dir string) {
	d := newFormalTraceDriver(t, "restart_head_before_gap", cov, dir)
	d.newBus(d.store)
	loadGate := newFormalTraceGate()
	firstLoad := true
	d.store.setLoadHook(func(ctx context.Context) error {
		if !firstLoad {
			return nil
		}
		firstLoad = false
		return loadGate.hook(ctx)
	})
	subCh := d.startSubscribeAsync(2)
	loadGate.waitEntered(t)
	d.checkpoint([]string{"SubscribeStart"}, d.state())
	d.bus.Publish(d.topic, map[string]any{"tag": "s0"})
	d.checkpoint([]string{"PublishStarting"}, d.state())
	d.bus.Publish(d.topic, map[string]any{"tag": "s1"})
	d.checkpoint([]string{"PublishStarting"}, d.state())
	d.store.setLoadHook(nil)
	loadGate.open()
	if err := d.waitErr(subCh); err != nil {
		t.Fatalf("Subscribe error = %v", err)
	}
	call := d.nextCall()
	if call.event != "event."+d.topic || call.params["tag"] != "s0" {
		t.Fatalf("delivery = %s %v, want event s0", call.event, call.params)
	}
	d.checkpoint([]string{"StartupLoadRestore", "StartupDrainAndCommit", "PromoteInflight"}, d.state())
	d.bus.Publish(d.topic, map[string]any{"tag": "e3"})
	d.checkpoint([]string{"PublishActive"}, d.state())
	d.bus.Publish(d.topic, map[string]any{"tag": "e4"})
	d.checkpoint([]string{"PublishActive"}, d.state())
	st := d.state()
	if st.Inflight != 1 || len(st.Pending) != 1 || st.Pending[0] != 4 || st.Floor != 3 || st.GapFrom != 2 || st.GapTo != 3 {
		t.Fatalf("pre-close state = %+v", st)
	}
	// Close cancels the blocked NotifyFunc; clearInflight returns seq 1 to the
	// front of pending while the last published snapshot keeps the head.
	d.closeBus()
	d.checkpoint([]string{"Close"}, d.state())
	st = d.state()
	if st.Phase != "closed" || st.Inflight != 0 || len(st.Pending) != 2 || st.Pending[0] != 1 || st.Pending[1] != 4 {
		t.Fatalf("closed state = %+v", st)
	}

	d.origin = "restarted"
	d.lastAck = 0
	d.dropped = 0
	d.newBus(d.store)
	var gap *GapError
	if err := d.subscribeSync(2); !errors.Is(err, ErrGap) || !errors.As(err, &gap) || gap.From() != 2 || gap.To() != 3 {
		t.Fatalf("restart Subscribe error = %v, want ErrGap 2..3", err)
	}
	restored := d.nextCall()
	if restored.event != "event."+d.topic || restored.params["tag"] != "s0" {
		t.Fatalf("restored head delivery = %s %v, want event s0", restored.event, restored.params)
	}
	d.checkpoint([]string{"Restart", "PromoteInflight"}, d.state())
	d.reply(restored, nil)
	gapCall := d.nextCall()
	if gapCall.event != "event.gap" || gapCall.paramInt("from") != 2 || gapCall.paramInt("to") != 3 {
		t.Fatalf("restart gap = %s %v, want event.gap 2..3", gapCall.event, gapCall.params)
	}
	d.lastAck = 1
	d.checkpoint([]string{"NotifyAck", "DeliverGapStart"}, d.state())
	d.reply(gapCall, nil)
	call4 := d.nextCall()
	if call4.event != "event."+d.topic || call4.params["tag"] != "e4" {
		t.Fatalf("tail delivery = %s %v, want event e4", call4.event, call4.params)
	}
	d.checkpoint([]string{"DeliverGapAck", "PromoteInflight"}, d.state())
	d.store.drainSaves()
	d.reply(call4, nil)
	d.store.waitSave(t)
	d.lastAck = 1
	d.checkpoint([]string{"NotifyAck"}, d.state())
	d.closeBus()
	d.checkpoint([]string{"Close"}, d.state())
}

// ---- rapid randomized real-Bus trace refinement ----------------------------

type rapidTraceTB struct {
	rt *rapid.T
}

func (r rapidTraceTB) Helper()                           {}
func (r rapidTraceTB) Fatalf(format string, args ...any) { r.rt.Fatalf(format, args...) }
func (r rapidTraceTB) Fatal(args ...any)                 { r.rt.Fatal(args...) }

type rapidTraceHits struct {
	ack, retry, overflow, gap, gapAck, partial    int
	guardDrop, staleDrop, restart, close, publish int
	genAck, genRetryDrop                          int
}

type rapidTraceRunner struct {
	tb       formalTraceTB
	d        *formalTraceDriver
	held     *formalTraceCall
	capacity int
	tag      int
	hits     *rapidTraceHits
}

func newRapidTraceRunner(tb formalTraceTB, dir, scenario string, capacity int, activate bool, hits *rapidTraceHits) *rapidTraceRunner {
	tb.Helper()
	d := newFormalTraceDriver(tb, scenario, newFormalTraceCoverage(), dir)
	d.activate = activate
	d.newBus(d.store)
	if err := d.subscribeSync(capacity); err != nil {
		tb.Fatalf("%s: Subscribe error = %v", scenario, err)
	}
	d.checkpoint([]string{"SubscribeStart", "StartupLoadRestore", "StartupDrainAndCommit"}, d.state())
	return &rapidTraceRunner{tb: tb, d: d, capacity: capacity, hits: hits}
}

func (r *rapidTraceRunner) activeState() formalTraceState {
	return r.d.state()
}

func (r *rapidTraceRunner) publish() {
	r.tb.Helper()
	st := r.activeState()
	if st.Phase != "active" || st.NextSeq > 5 {
		r.d.t.Fatalf("%s: publish in state %+v", r.d.scenario, st)
	}
	tag := fmt.Sprintf("p%d", r.tag)
	r.tag++
	beforeFloor := st.Floor
	r.d.bus.Publish(r.d.topic, map[string]any{"tag": tag})
	r.hits.publish++
	if r.held != nil {
		after := r.activeState()
		if after.Floor > beforeFloor {
			r.hits.overflow++
		}
		r.d.checkpoint([]string{"PublishActive"}, after)
		return
	}
	if len(st.Pending) != 0 || st.Inflight != 0 || st.GapFrom != 0 {
		r.d.t.Fatalf("%s: idle publish precondition failed in state %+v", r.d.scenario, st)
	}
	call := r.d.nextCall()
	if call.event != "event."+r.d.topic || call.params["tag"] != tag {
		r.d.t.Fatalf("%s: publish delivery = %s %v, want event %s", r.d.scenario, call.event, call.params, tag)
	}
	r.held = &call
	r.d.checkpoint([]string{"PublishActive", "PromoteInflight"}, r.d.state())
}

func (r *rapidTraceRunner) releaseEventRetry() {
	r.tb.Helper()
	if r.held == nil || r.held.event == "event.gap" {
		r.d.t.Fatalf("%s: retry without event notify", r.d.scenario)
	}
	call := r.held
	r.held = nil
	r.d.reply(*call, errors.New("formal: transient notify failure"))
	next := r.d.nextCall()
	if next.event != call.event || next.params["tag"] != call.params["tag"] {
		r.d.t.Fatalf("%s: retry = %s %v, want same %s %v", r.d.scenario, next.event, next.params, call.event, call.params)
	}
	r.held = &next
	r.hits.retry++
	r.d.checkpoint([]string{"NotifyRetry"}, r.d.state())
}

func (r *rapidTraceRunner) releaseEventAck() {
	r.tb.Helper()
	if r.held == nil || r.held.event == "event.gap" {
		r.d.t.Fatalf("%s: ack without event notify", r.d.scenario)
	}
	call := r.held
	r.held = nil
	st := r.d.state()
	gapReady := st.GapFrom != 0 && (len(st.Pending) == 0 || st.Pending[0] > st.GapFrom)
	hasPending := len(st.Pending) > 0
	if !gapReady && !hasPending {
		r.d.store.drainSaves()
	}
	r.d.reply(*call, nil)
	r.hits.ack++
	ackGen := st.Gen
	switch {
	case gapReady:
		next := r.d.nextCall()
		if next.event != "event.gap" {
			r.d.t.Fatalf("%s: after ack got %s %v, want event.gap", r.d.scenario, next.event, next.params)
		}
		r.held = &next
		r.hits.gap++
		r.d.lastAck = ackGen
		r.d.checkpoint([]string{"NotifyAck", "DeliverGapStart"}, r.d.state())
	case hasPending:
		next := r.d.nextCall()
		if next.event != "event."+r.d.topic {
			r.d.t.Fatalf("%s: after ack got %s %v, want event delivery", r.d.scenario, next.event, next.params)
		}
		r.held = &next
		r.d.lastAck = ackGen
		r.d.checkpoint([]string{"NotifyAck", "PromoteInflight"}, r.d.state())
	default:
		r.d.store.waitSave(r.tb)
		r.d.lastAck = ackGen
		r.d.checkpoint([]string{"NotifyAck"}, r.d.state())
	}
}

func (r *rapidTraceRunner) releaseGap() {
	r.tb.Helper()
	if r.held == nil || r.held.event != "event.gap" {
		r.d.t.Fatalf("%s: gap ack without gap notify", r.d.scenario)
	}
	call := r.held
	r.held = nil
	st := r.d.state()
	if st.GapFrom == 0 {
		r.d.t.Fatalf("%s: gap ack with no gap state", r.d.scenario)
	}
	snap := call.paramInt("to")
	partial := snap < st.GapTo
	gapFrom, gapTo := st.GapFrom, st.GapTo
	if snap >= gapTo {
		gapFrom, gapTo = 0, 0
	} else if snap >= gapFrom {
		gapFrom = snap + 1
	}
	nextGapReady := gapFrom != 0 && (len(st.Pending) == 0 || st.Pending[0] > gapFrom)
	hasPending := len(st.Pending) > 0
	if !nextGapReady && !hasPending {
		r.d.store.drainSaves()
	}
	r.d.reply(*call, nil)
	r.hits.gapAck++
	if partial {
		r.hits.partial++
	}
	switch {
	case nextGapReady:
		next := r.d.nextCall()
		if next.event != "event.gap" {
			r.d.t.Fatalf("%s: after gap ack got %s %v, want event.gap", r.d.scenario, next.event, next.params)
		}
		r.held = &next
		r.d.checkpoint([]string{"DeliverGapAck", "DeliverGapStart"}, r.d.state())
	case hasPending:
		next := r.d.nextCall()
		if next.event != "event."+r.d.topic {
			r.d.t.Fatalf("%s: after gap ack got %s %v, want event delivery", r.d.scenario, next.event, next.params)
		}
		r.held = &next
		r.d.gapDeliv = 0
		r.d.checkpoint([]string{"DeliverGapAck", "PromoteInflight"}, r.d.state())
	default:
		r.d.store.waitSave(r.tb)
		r.d.gapDeliv = 0
		r.d.checkpoint([]string{"DeliverGapAck"}, r.d.state())
	}
}

func (r *rapidTraceRunner) dropGuard() {
	r.tb.Helper()
	st := r.activeState()
	if r.held != nil || st.Phase != "active" || st.NextSeq > 5 {
		r.d.t.Fatalf("%s: guard drop precondition failed: %+v", r.d.scenario, st)
	}
	if len(st.Pending) != 0 || st.Inflight != 0 || st.GapFrom != 0 {
		r.d.t.Fatalf("%s: guard drop needs idle state: %+v", r.d.scenario, st)
	}
	seq := st.NextSeq
	r.d.setGuard(ErrRevoked)
	r.d.store.drainSaves()
	r.d.bus.Publish(r.d.topic, map[string]any{"tag": fmt.Sprintf("gd%d", seq)})
	r.d.store.waitSave(r.tb)
	r.d.store.waitSave(r.tb)
	r.d.setGuard(nil)
	r.d.dropped = seq
	r.hits.guardDrop++
	r.d.checkpoint([]string{"PublishActive", "GuardOrStaleDrop"}, r.d.state())
}

func (r *rapidTraceRunner) dropStale() {
	r.tb.Helper()
	st := r.activeState()
	if r.held != nil || st.Phase != "active" || st.NextSeq > 5 || st.Gen == 0 {
		r.d.t.Fatalf("%s: stale drop precondition failed: %+v", r.d.scenario, st)
	}
	if len(st.Pending) != 0 || st.Inflight != 0 || st.GapFrom != 0 {
		r.d.t.Fatalf("%s: stale drop needs idle state: %+v", r.d.scenario, st)
	}
	oldGen := st.Gen
	newGen := 1
	if oldGen == 1 {
		newGen = 2
	}
	seq := st.NextSeq
	r.d.setGen(newGen)
	r.d.checkpoint([]string{"SetGeneration"}, r.d.state())
	r.d.store.drainSaves()
	r.d.bus.Publish(r.d.topic, map[string]any{"tag": fmt.Sprintf("sd%d", seq)})
	r.d.store.waitSave(r.tb)
	r.d.store.waitSave(r.tb)
	r.d.dropped = seq
	r.hits.staleDrop++
	r.d.checkpoint([]string{"PublishActive", "GuardOrStaleDrop"}, r.d.state())
	r.d.setGen(oldGen)
	r.d.checkpoint([]string{"SetGeneration"}, r.d.state())
}

func (r *rapidTraceRunner) changeGenWhileHeld() {
	r.tb.Helper()
	if r.held == nil || r.held.event == "event.gap" {
		r.d.t.Fatalf("%s: mid-notify generation change without event notify", r.d.scenario)
	}
	st := r.activeState()
	if st.Gen == 0 || st.Inflight == 0 || len(st.Pending) != 0 || st.GapFrom != 0 {
		r.d.t.Fatalf("%s: mid-notify generation change precondition failed: %+v", r.d.scenario, st)
	}
	if st.CurGen != st.Gen {
		r.d.t.Fatalf("%s: in-flight dispatch gen=%d != cur_gen=%d", r.d.scenario, st.Gen, st.CurGen)
	}
	newGen := 1
	if st.Gen == 1 {
		newGen = 2
	}
	r.d.setGen(newGen)
	r.d.checkpoint([]string{"SetGeneration"}, r.d.state())
}

func (r *rapidTraceRunner) releaseEventAckWithGenChange() {
	r.tb.Helper()
	if r.held == nil || r.held.event == "event.gap" {
		r.d.t.Fatalf("%s: generation-change ack without event notify", r.d.scenario)
	}
	call := r.held
	oldGen := r.activeState().Gen
	r.changeGenWhileHeld()
	r.held = nil
	st := r.activeState()
	if len(st.Pending) != 0 {
		r.d.t.Fatalf("%s: generation-change ack needs empty pending: %+v", r.d.scenario, st)
	}
	r.d.store.drainSaves()
	r.d.reply(*call, nil)
	r.hits.ack++
	r.d.store.waitSave(r.tb)
	r.d.lastAck = st.Gen
	r.d.checkpoint([]string{"NotifyAck"}, r.d.state())
	if st.CurGen != oldGen {
		r.d.setGen(oldGen)
		r.d.checkpoint([]string{"SetGeneration"}, r.d.state())
	}
	r.hits.genAck++
}

func (r *rapidTraceRunner) retryThenStaleDrop() {
	r.tb.Helper()
	if r.held == nil || r.held.event == "event.gap" {
		r.d.t.Fatalf("%s: retry stale drop without event notify", r.d.scenario)
	}
	st := r.activeState()
	if st.Gen == 0 || st.Inflight == 0 || len(st.Pending) != 0 || st.GapFrom != 0 {
		r.d.t.Fatalf("%s: retry stale drop precondition failed: %+v", r.d.scenario, st)
	}
	oldGen := st.Gen
	r.releaseEventRetry()
	r.changeGenWhileHeld()
	call := r.held
	r.held = nil
	st = r.activeState()
	seq := st.Inflight
	r.d.store.drainSaves()
	r.d.reply(*call, errors.New("formal: transient notify failure"))
	// When the retry dispatch was the first notify of an iteration, the bus's
	// activate callback may retry notify once more inside that iteration before
	// the next dispatch re-checks generationAllowed and drops the event. Fail
	// any such extra notify attempt until the drop persist lands.
	deadline := time.After(10 * time.Second)
	for saved := false; !saved; {
		select {
		case extra := <-r.d.calls:
			if extra.event != call.event || extra.params["tag"] != call.params["tag"] {
				r.d.t.Fatalf("%s: unexpected extra notify %s %v, want %s %v",
					r.d.scenario, extra.event, extra.params, call.event, call.params)
			}
			r.d.reply(extra, errors.New("formal: transient notify failure"))
		case <-r.d.store.saveCh:
			saved = true
		case <-deadline:
			r.d.t.Fatalf("%s: timed out waiting for stale drop persist", r.d.scenario)
		}
	}
	r.d.dropped = seq
	r.hits.staleDrop++
	r.d.checkpoint([]string{"GuardOrStaleDrop"}, r.d.state())
	if st.CurGen != oldGen {
		r.d.setGen(oldGen)
		r.d.checkpoint([]string{"SetGeneration"}, r.d.state())
	}
	r.hits.genRetryDrop++
}

func (r *rapidTraceRunner) closeActive() {
	r.tb.Helper()
	st := r.activeState()
	if st.Phase != "active" {
		r.d.t.Fatalf("%s: close in state %+v", r.d.scenario, st)
	}
	r.d.closeBus()
	r.held = nil
	r.d.gapDeliv = 0
	r.hits.close++
	r.d.checkpoint([]string{"Close"}, r.d.state())
}

func (r *rapidTraceRunner) restart() {
	r.tb.Helper()
	st := r.activeState()
	if st.Phase != "closed" {
		r.d.t.Fatalf("%s: restart in state %+v", r.d.scenario, st)
	}
	r.d.origin = "restarted"
	r.d.lastAck = 0
	r.d.dropped = 0
	r.d.gapDeliv = 0
	r.d.newBus(r.d.store)
	err := r.d.subscribeSync(r.capacity)
	if err != nil && !errors.Is(err, ErrGap) {
		r.d.t.Fatalf("%s: restart Subscribe error = %v", r.d.scenario, err)
	}
	st = r.d.state()
	busy := st.Inflight != 0 || len(st.Pending) != 0 || st.GapFrom != 0
	if busy {
		call := r.d.nextCall()
		r.held = &call
		if call.event == "event.gap" {
			r.d.checkpoint([]string{"Restart", "DeliverGapStart"}, r.d.state())
		} else {
			if call.event != "event."+r.d.topic {
				r.d.t.Fatalf("%s: restart delivery = %s %v", r.d.scenario, call.event, call.params)
			}
			r.d.checkpoint([]string{"Restart", "PromoteInflight"}, r.d.state())
		}
	} else {
		r.held = nil
		r.d.checkpoint([]string{"Restart"}, r.d.state())
	}
	r.hits.restart++
}

func (r *rapidTraceRunner) cleanup() {
	if r.d == nil {
		return
	}
	if r.d.bus != nil {
		r.d.bus.Close()
	}
	r.d.rec.close()
}

func rapidTraceWitnessPartialGap(t *testing.T, dir string, hits *rapidTraceHits) {
	t.Helper()
	r := newRapidTraceRunner(t, dir, "rapid_witness_partial_gap", 2, false, hits)
	defer r.cleanup()
	r.publish()
	r.publish()
	r.publish()
	r.releaseEventAck()
	r.publish()
	r.publish()
	r.releaseGap()
	r.releaseGap()
	r.releaseEventAck()
	r.releaseEventAck()
	r.closeActive()
}

func rapidTraceWitnessRetryDropRestart(t *testing.T, dir string, hits *rapidTraceHits) {
	t.Helper()
	r := newRapidTraceRunner(t, dir, "rapid_witness_retry_drop_restart", 2, false, hits)
	defer r.cleanup()
	r.publish()
	r.releaseEventRetry()
	r.releaseEventAck()
	r.dropStale()
	r.dropGuard()
	r.publish()
	r.releaseEventAck()
	r.closeActive()
	r.restart()
	r.closeActive()
}

func rapidTraceWitnessMidNotifyGenChange(t *testing.T, dir string, hits *rapidTraceHits) {
	t.Helper()
	r := newRapidTraceRunner(t, dir, "rapid_witness_mid_notify_gen_change", 2, false, hits)
	defer r.cleanup()
	r.publish()
	r.releaseEventAckWithGenChange()
	r.publish()
	r.retryThenStaleDrop()
	r.closeActive()
}

// TestRapidEventBusTraceRefinement generates randomized real-Bus action
// sequences with pgregory.net/rapid, checks the modeled state projection and
// safety invariants after every action, and optionally exports rapid JSONL
// traces (PERSONA_EVENTBUS_RAPID_TRACE_DIR or EVENTBUS_EXPORT_RAPID_TRACES=1)
// for validation against the TLC graph with trace_validator.py.
func TestRapidEventBusTraceRefinement(t *testing.T) {
	dir := formalTraceDir(true)
	hits := &rapidTraceHits{}
	rapidTraceWitnessPartialGap(t, dir, hits)
	rapidTraceWitnessRetryDropRestart(t, dir, hits)
	rapidTraceWitnessMidNotifyGenChange(t, dir, hits)
	trial := 0
	rapid.Check(t, func(rt *rapid.T) {
		capacity := rapid.SampledFrom([]int{1, 2}).Draw(rt, "capacity")
		activate := rapid.Bool().Draw(rt, "activate")
		steps := rapid.IntRange(2, 10).Draw(rt, "steps")
		idx := trial
		trial++
		r := newRapidTraceRunner(rapidTraceTB{rt: rt}, dir, fmt.Sprintf("rapid_%03d", idx), capacity, activate, hits)
		defer r.cleanup()
		for step := 0; step < steps; step++ {
			st := r.activeState()
			if st.Phase == "closed" {
				if rapid.Bool().Draw(rt, fmt.Sprintf("restart%d", step)) {
					r.restart()
				} else {
					break
				}
				continue
			}
			var options []string
			switch {
			case r.held != nil && r.held.event == "event.gap":
				options = []string{"gap", "close"}
				if st.NextSeq <= 5 {
					options = append(options, "publish")
				}
			case r.held != nil:
				options = []string{"ack", "retry", "close"}
				if st.NextSeq <= 5 {
					options = append(options, "publish")
				}
				if st.Gen != 0 && st.CurGen == st.Gen && len(st.Pending) == 0 && st.GapFrom == 0 {
					options = append(options, "ackGenChange", "retryStaleDrop")
				}
			default:
				options = []string{"close"}
				if st.NextSeq <= 5 {
					options = append(options, "publish", "guardDrop")
					if st.Gen != 0 {
						options = append(options, "staleDrop")
					}
				}
			}
			switch rapid.SampledFrom(options).Draw(rt, fmt.Sprintf("op%d", step)) {
			case "publish":
				r.publish()
			case "ack":
				r.releaseEventAck()
			case "ackGenChange":
				r.releaseEventAckWithGenChange()
			case "retryStaleDrop":
				r.retryThenStaleDrop()
			case "retry":
				r.releaseEventRetry()
			case "gap":
				r.releaseGap()
			case "guardDrop":
				r.dropGuard()
			case "staleDrop":
				r.dropStale()
			case "close":
				r.closeActive()
			}
		}
	})
	if hits.ack == 0 || hits.retry == 0 || hits.overflow == 0 || hits.gap == 0 ||
		hits.gapAck == 0 || hits.partial == 0 || hits.guardDrop == 0 ||
		hits.staleDrop == 0 || hits.restart == 0 || hits.close == 0 ||
		hits.genAck == 0 || hits.genRetryDrop == 0 {
		t.Fatalf("rapid trace refinement missed a branch: %+v", hits)
	}
}
