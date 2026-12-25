package jobrunner

// Formal trace refinement tests for the bounded JobRunner TLA+ model
// (spec/formal/jobrunner/JobRunner.tla). Every scenario drives the real
// Runner, StateStore, hostmodule.Guard and a scripted HubOnCallTarget through
// deterministic critical paths plus bounded rapid randomized interleavings,
// checks every projected state against the exact TLA transition relation and
// safety invariants, and records JSONL checkpoints in the closed TLA state
// vocabulary.
//
// Ordinary `go test` writes nothing. Setting JOBRUNNER_EXPORT_TRACES=1 (or
// JOBRUNNER_TRACE_DIR to a directory) exports the deterministic scenario
// traces under spec/formal/jobrunner/traces. Setting JOBRUNNER_RAPID_TRACE_DIR
// exports a bounded sample of rapid randomized traces to that external
// directory for independent validation by spec/formal/harness/trace_validator.py.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	contract "github.com/nwverse/persona/server/internal/extension/hostmodule"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
	"pgregory.net/rapid"
)

const (
	jrFormalExt          = contract.ModuleExtensionID("trace-ext")
	jrFormalQueue        = "queue/trace"
	jrFormalLeaseSeconds = 30
	jrFormalMaxConc      = 1
)

// jrFormalRequiredActions mirrors required_actions in
// spec/formal/jobrunner/module.json and the operators of Next in JobRunner.tla.
var jrFormalRequiredActions = []string{
	"EnableRunner",
	"DisableRunner",
	"EnableExtension",
	"DisableExtension",
	"DeclareQueue",
	"Enqueue",
	"ClockAdvance",
	"Claim",
	"ClaimRefused",
	"Ack",
	"Retry",
	"DeadLetter",
	"LeaseExpire",
	"ReleaseUnstarted",
	"FencedOutcome",
	"StaleOutcome",
	"FencePreviousRuns",
	"Restart",
}

type jrTraceState struct {
	RunnerEnabled bool   `json:"runnerEnabled"`
	Gen           int    `json:"gen"`
	GenActive     bool   `json:"genActive"`
	Declared      bool   `json:"declared"`
	Owner         string `json:"owner"`
	LeaseSeq      int    `json:"leaseSeq"`
	FencedOnce    bool   `json:"fencedOnce"`
	J1State       string `json:"j1State"`
	J2State       string `json:"j2State"`
	J1Lease       int    `json:"j1Lease"`
	J2Lease       int    `json:"j2Lease"`
	J1Run         string `json:"j1Run"`
	J2Run         string `json:"j2Run"`
	J1ClaimGen    int    `json:"j1ClaimGen"`
	J2ClaimGen    int    `json:"j2ClaimGen"`
	J1DoneGen     int    `json:"j1DoneGen"`
	J2DoneGen     int    `json:"j2DoneGen"`
	J1Slot        bool   `json:"j1Slot"`
	J2Slot        bool   `json:"j2Slot"`
	J1End         string `json:"j1End"`
	J2End         string `json:"j2End"`
	J1Retried     bool   `json:"j1Retried"`
	J2Retried     bool   `json:"j2Retried"`
}

type jrTraceCheckpoint struct {
	Scenario string       `json:"scenario"`
	Seq      int          `json:"seq"`
	Actions  []string     `json:"actions"`
	State    jrTraceState `json:"state"`
}

func jrModelInit() jrTraceState {
	return jrTraceState{
		Owner:   "m1",
		J1State: "none", J2State: "none",
		J1Run: "none", J2Run: "none",
		J1End: "none", J2End: "none",
	}
}

func jrGetState(m jrTraceState, j int) string {
	if j == 0 {
		return m.J1State
	}
	return m.J2State
}

func jrSetState(m *jrTraceState, j int, v string) {
	if j == 0 {
		m.J1State = v
	} else {
		m.J2State = v
	}
}

func jrGetLease(m jrTraceState, j int) int {
	if j == 0 {
		return m.J1Lease
	}
	return m.J2Lease
}

func jrSetLease(m *jrTraceState, j int, v int) {
	if j == 0 {
		m.J1Lease = v
	} else {
		m.J2Lease = v
	}
}

func jrGetRun(m jrTraceState, j int) string {
	if j == 0 {
		return m.J1Run
	}
	return m.J2Run
}

func jrSetRun(m *jrTraceState, j int, v string) {
	if j == 0 {
		m.J1Run = v
	} else {
		m.J2Run = v
	}
}

func jrGetClaimGen(m jrTraceState, j int) int {
	if j == 0 {
		return m.J1ClaimGen
	}
	return m.J2ClaimGen
}

func jrSetClaimGen(m *jrTraceState, j int, v int) {
	if j == 0 {
		m.J1ClaimGen = v
	} else {
		m.J2ClaimGen = v
	}
}

func jrGetDoneGen(m jrTraceState, j int) int {
	if j == 0 {
		return m.J1DoneGen
	}
	return m.J2DoneGen
}

func jrSetDoneGen(m *jrTraceState, j int, v int) {
	if j == 0 {
		m.J1DoneGen = v
	} else {
		m.J2DoneGen = v
	}
}

func jrGetSlot(m jrTraceState, j int) bool {
	if j == 0 {
		return m.J1Slot
	}
	return m.J2Slot
}

func jrSetSlot(m *jrTraceState, j int, v bool) {
	if j == 0 {
		m.J1Slot = v
	} else {
		m.J2Slot = v
	}
}

func jrGetEnd(m jrTraceState, j int) string {
	if j == 0 {
		return m.J1End
	}
	return m.J2End
}

func jrSetEnd(m *jrTraceState, j int, v string) {
	if j == 0 {
		m.J1End = v
	} else {
		m.J2End = v
	}
}

func jrSetRetried(m *jrTraceState, j int, v bool) {
	if j == 0 {
		m.J1Retried = v
	} else {
		m.J2Retried = v
	}
}

func jrActiveCount(m jrTraceState) int {
	n := 0
	if m.J1Slot {
		n++
	}
	if m.J2Slot {
		n++
	}
	return n
}

func jrHasPendingDue(m jrTraceState) bool {
	return m.J1State == "pending_due" || m.J2State == "pending_due"
}

func jrClaimEnabled(m jrTraceState) bool {
	return m.RunnerEnabled && m.GenActive && m.Declared &&
		jrHasPendingDue(m) && jrActiveCount(m) < jrFormalMaxConc && m.LeaseSeq < 4
}

// jrModelNext mirrors one TLA action of JobRunner.tla under Strict = TRUE.
// Each action can have several parameter choices (job, due deadline), so the
// transition relation returns every possible next state for the base action.
func jrModelNext(m jrTraceState, action string) []jrTraceState {
	var out []jrTraceState
	add := func(next jrTraceState) { out = append(out, next) }
	switch action {
	case "EnableRunner":
		if !m.RunnerEnabled {
			next := m
			next.RunnerEnabled = true
			add(next)
		}
	case "DisableRunner":
		if m.RunnerEnabled {
			next := m
			next.RunnerEnabled = false
			next.GenActive = false
			add(next)
		}
	case "EnableExtension":
		if m.RunnerEnabled && m.Gen < 2 {
			next := m
			next.Gen++
			next.GenActive = true
			add(next)
		}
	case "DisableExtension":
		if m.GenActive {
			next := m
			next.GenActive = false
			add(next)
		}
	case "DeclareQueue":
		if !m.Declared {
			next := m
			next.Declared = true
			add(next)
		}
	case "Enqueue":
		for j := 0; j < 2; j++ {
			if jrGetState(m, j) != "none" {
				continue
			}
			for _, due := range []bool{true, false} {
				next := m
				if due {
					jrSetState(&next, j, "pending_due")
				} else {
					jrSetState(&next, j, "pending_future")
				}
				add(next)
			}
		}
	case "ClockAdvance":
		for j := 0; j < 2; j++ {
			if jrGetState(m, j) == "pending_future" {
				next := m
				jrSetState(&next, j, "pending_due")
				add(next)
			}
		}
	case "Claim":
		for j := 0; j < 2; j++ {
			if !m.RunnerEnabled || !m.GenActive || !m.Declared ||
				jrGetState(m, j) != "pending_due" || jrActiveCount(m) >= jrFormalMaxConc || m.LeaseSeq >= 4 {
				continue
			}
			next := m
			jrSetState(&next, j, "leased")
			jrSetLease(&next, j, m.LeaseSeq+1)
			jrSetRun(&next, j, m.Owner)
			jrSetClaimGen(&next, j, m.Gen)
			jrSetDoneGen(&next, j, 0)
			jrSetSlot(&next, j, true)
			next.LeaseSeq++
			add(next)
		}
	case "ClaimRefused":
		if !jrClaimEnabled(m) {
			add(m)
		}
	case "Ack":
		for j := 0; j < 2; j++ {
			if jrGetState(m, j) != "leased" || !jrGetSlot(m, j) ||
				!m.RunnerEnabled || !m.GenActive || jrGetClaimGen(m, j) != m.Gen {
				continue
			}
			next := m
			jrSetState(&next, j, "completed")
			jrSetLease(&next, j, 0)
			jrSetRun(&next, j, "none")
			jrSetDoneGen(&next, j, m.Gen)
			jrSetSlot(&next, j, false)
			if jrGetEnd(next, j) == "none" {
				jrSetEnd(&next, j, "completed")
			}
			add(next)
		}
	case "Retry":
		for j := 0; j < 2; j++ {
			if jrGetState(m, j) != "leased" || !jrGetSlot(m, j) ||
				!m.RunnerEnabled || !m.GenActive || jrGetClaimGen(m, j) != m.Gen {
				continue
			}
			for _, due := range []bool{true, false} {
				next := m
				if due {
					jrSetState(&next, j, "pending_due")
				} else {
					jrSetState(&next, j, "pending_future")
				}
				jrSetRetried(&next, j, true)
				jrSetLease(&next, j, 0)
				jrSetRun(&next, j, "none")
				jrSetClaimGen(&next, j, 0)
				jrSetDoneGen(&next, j, 0)
				jrSetSlot(&next, j, false)
				add(next)
			}
		}
	case "DeadLetter":
		for j := 0; j < 2; j++ {
			if jrGetState(m, j) != "leased" || !jrGetSlot(m, j) ||
				!m.RunnerEnabled || !m.GenActive || jrGetClaimGen(m, j) != m.Gen {
				continue
			}
			next := m
			jrSetState(&next, j, "unknown")
			jrSetLease(&next, j, 0)
			jrSetRun(&next, j, "none")
			jrSetDoneGen(&next, j, 0)
			jrSetSlot(&next, j, false)
			if jrGetEnd(next, j) == "none" {
				jrSetEnd(&next, j, "unknown")
			}
			add(next)
		}
	case "LeaseExpire":
		for j := 0; j < 2; j++ {
			if jrGetState(m, j) != "leased" {
				continue
			}
			next := m
			jrSetState(&next, j, "unknown")
			jrSetLease(&next, j, 0)
			jrSetRun(&next, j, "none")
			jrSetDoneGen(&next, j, 0)
			jrSetSlot(&next, j, false)
			if jrGetEnd(next, j) == "none" {
				jrSetEnd(&next, j, "expired")
			}
			add(next)
		}
	case "ReleaseUnstarted":
		for j := 0; j < 2; j++ {
			if jrGetState(m, j) != "leased" || !jrGetSlot(m, j) {
				continue
			}
			if m.RunnerEnabled && m.GenActive && jrGetClaimGen(m, j) == m.Gen {
				continue
			}
			next := m
			jrSetState(&next, j, "pending_due")
			jrSetLease(&next, j, 0)
			jrSetRun(&next, j, "none")
			jrSetClaimGen(&next, j, 0)
			jrSetDoneGen(&next, j, 0)
			jrSetSlot(&next, j, false)
			add(next)
		}
	case "FencedOutcome":
		for j := 0; j < 2; j++ {
			if jrGetState(m, j) != "leased" || !jrGetSlot(m, j) {
				continue
			}
			if m.RunnerEnabled && m.GenActive && jrGetClaimGen(m, j) == m.Gen {
				continue
			}
			next := m
			jrSetState(&next, j, "unknown")
			jrSetLease(&next, j, 0)
			jrSetRun(&next, j, "none")
			jrSetDoneGen(&next, j, 0)
			jrSetSlot(&next, j, false)
			if jrGetEnd(next, j) == "none" {
				jrSetEnd(&next, j, "fenced")
			}
			add(next)
		}
	case "StaleOutcome":
		for j := 0; j < 2; j++ {
			if jrGetState(m, j) == "none" {
				continue
			}
			if jrGetState(m, j) == "leased" && jrGetSlot(m, j) {
				continue
			}
			add(m)
			break
		}
	case "FencePreviousRuns":
		eligible := !m.FencedOnce
		for j := 0; j < 2; j++ {
			if jrGetState(m, j) == "leased" && jrGetRun(m, j) != m.Owner {
				eligible = true
			}
		}
		if eligible {
			next := m
			for j := 0; j < 2; j++ {
				if jrGetState(m, j) == "leased" && jrGetRun(m, j) != m.Owner {
					jrSetState(&next, j, "unknown")
					jrSetLease(&next, j, 0)
					jrSetRun(&next, j, "none")
					jrSetDoneGen(&next, j, 0)
					jrSetSlot(&next, j, false)
					if jrGetEnd(next, j) == "none" {
						jrSetEnd(&next, j, "unknown")
					}
				}
			}
			next.FencedOnce = true
			add(next)
		}
	case "Restart":
		if m.Owner != "m3" {
			next := m
			if m.Owner == "m1" {
				next.Owner = "m2"
			} else {
				next.Owner = "m3"
			}
			next.RunnerEnabled = false
			next.GenActive = false
			next.Declared = false
			next.FencedOnce = false
			next.J1Slot = false
			next.J2Slot = false
			add(next)
		}
	}
	return out
}

func jrModelAdvance(start jrTraceState, actions []string) []jrTraceState {
	cur := []jrTraceState{start}
	for _, action := range actions {
		var next []jrTraceState
		for _, st := range cur {
			next = append(next, jrModelNext(st, action)...)
		}
		cur = next
		if len(cur) == 0 {
			return nil
		}
	}
	return cur
}

func jrAssertInvariants(tb jrTB, step string, st jrTraceState) {
	tb.Helper()
	if jrActiveCount(st) > jrFormalMaxConc {
		tb.Fatalf("%s: I1_ConcurrencyBound violated: active=%d", step, jrActiveCount(st))
	}
	for j := 0; j < 2; j++ {
		name := fmt.Sprintf("j%d", j+1)
		state := jrGetState(st, j)
		lease := jrGetLease(st, j)
		run := jrGetRun(st, j)
		slot := jrGetSlot(st, j)
		if (state == "leased") != (lease != 0 && run != "none") {
			tb.Fatalf("%s: I2_UniqueLease violated for %s: state=%s lease=%d run=%s", step, name, state, lease, run)
		}
		if state != "leased" && (lease != 0 || run != "none" || slot) {
			tb.Fatalf("%s: I2_UniqueLease violated for %s: state=%s lease=%d run=%s slot=%v", step, name, state, lease, run, slot)
		}
		if slot && (state != "leased" || run != st.Owner) {
			tb.Fatalf("%s: I2_UniqueLease violated for %s: slot=%v state=%s run=%s owner=%s", step, name, slot, state, run, st.Owner)
		}
		if state == "leased" && jrGetClaimGen(st, j) == 0 {
			tb.Fatalf("%s: I2_UniqueLease violated for %s: leased without claim generation", step, name)
		}
		end := jrGetEnd(st, j)
		if (end == "completed" || end == "unknown") && state != end {
			tb.Fatalf("%s: I3_TerminalIrreversible violated for %s: end=%s state=%s", step, name, end, state)
		}
		if state == "completed" && jrGetClaimGen(st, j) > 0 {
			if jrGetDoneGen(st, j) != jrGetClaimGen(st, j) || jrGetDoneGen(st, j) == 0 {
				tb.Fatalf("%s: I4_GenerationFence violated for %s: claimGen=%d doneGen=%d",
					step, name, jrGetClaimGen(st, j), jrGetDoneGen(st, j))
			}
		}
		if end == "fenced" && (state != "unknown" || slot) {
			tb.Fatalf("%s: I4_GenerationFence violated for %s: end=fenced state=%s slot=%v", step, name, state, slot)
		}
		if end == "expired" && (state != "unknown" || slot) {
			tb.Fatalf("%s: I6_LeaseExpiryNoReplay violated for %s: end=expired state=%s slot=%v", step, name, state, slot)
		}
	}
	if st.FencedOnce {
		for j := 0; j < 2; j++ {
			if jrGetState(st, j) == "leased" && (jrGetRun(st, j) != st.Owner || !jrGetSlot(st, j)) {
				tb.Fatalf("%s: I5_RestartRecovery violated for j%d: run=%s owner=%s slot=%v",
					step, j+1, jrGetRun(st, j), st.Owner, jrGetSlot(st, j))
			}
		}
	}
	if st.J1State == "leased" && st.J2State == "leased" && st.J1Lease == st.J2Lease {
		tb.Fatalf("%s: I2_UniqueLease violated: duplicate lease token %d", step, st.J1Lease)
	}
}

type jrTB interface {
	Helper()
	Fatal(args ...any)
	Fatalf(format string, args ...any)
}

type jrTraceRecorder struct {
	mu       sync.Mutex
	scenario string
	rows     []jrTraceCheckpoint
	coverage map[string]int
}

func newJRTraceRecorder(scenario string) *jrTraceRecorder {
	return &jrTraceRecorder{scenario: scenario, coverage: map[string]int{}}
}

func (r *jrTraceRecorder) record(actions []string, st jrTraceState) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rowActions := make([]string, len(actions))
	copy(rowActions, actions)
	for _, action := range actions {
		r.coverage[action]++
	}
	r.rows = append(r.rows, jrTraceCheckpoint{
		Scenario: r.scenario,
		Seq:      len(r.rows),
		Actions:  rowActions,
		State:    st,
	})
}

func (r *jrTraceRecorder) writeFile(dir, name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var data []byte
	for _, row := range r.rows {
		line, err := json.Marshal(row)
		if err != nil {
			return err
		}
		data = append(data, line...)
		data = append(data, '\n')
	}
	return os.WriteFile(filepath.Join(dir, name+".jsonl"), data, 0o644)
}

type jrClock struct {
	mu  sync.Mutex
	now time.Time
}

func newJRClock(start time.Time) *jrClock {
	return &jrClock{now: start.UTC()}
}

func (c *jrClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *jrClock) Advance(d time.Duration) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	return c.now
}

type jrScript func(ctx context.Context, claimed ClaimedJob) (Outcome, error)

type jrTarget struct {
	mu         sync.Mutex
	eligible   bool
	scripts    map[string]jrScript
	dispatched []string
}

func newJRTarget() *jrTarget {
	return &jrTarget{eligible: true, scripts: map[string]jrScript{}}
}

func (p *jrTarget) IsHubOnCall(contract.ModuleExtensionID, string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.eligible
}

func (p *jrTarget) DispatchJob(ctx context.Context, claimed ClaimedJob) (Outcome, error) {
	p.mu.Lock()
	fn := p.scripts[claimed.Job().Dedup]
	p.dispatched = append(p.dispatched, claimed.Job().ID)
	p.mu.Unlock()
	if fn == nil {
		return AckOutcome(), nil
	}
	return fn(ctx, claimed)
}

func (p *jrTarget) callSnapshot() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.dispatched...)
}

type jrJobMeta struct {
	abs      string
	realID   string
	dedup    string
	lease    int
	run      string
	claimGen int
	doneGen  int
	end      string
	slot     bool
	retried  bool
	claimed  *ClaimedJob
}

type jrDriver struct {
	tb         jrTB
	scenario   string
	clock      *jrClock
	store      *StateStore
	hook       *jrHookStore
	runner     *Runner
	target     *jrTarget
	rec        *jrTraceRecorder
	meta       map[string]*jrJobMeta
	realToAbs  map[string]string
	gen        int
	genActive  bool
	declared   bool
	fencedOnce bool
	leaseSeq   int
	ownerIndex int
	modelState jrTraceState
	emitted    int
	afterClaim func(ClaimedJob)
}

func newJRDriver(tb jrTB, scenario string) *jrDriver {
	tb.Helper()
	start := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	d := &jrDriver{
		tb: tb, scenario: scenario, clock: newJRClock(start),
		store: NewStateStore(), target: newJRTarget(),
		rec: newJRTraceRecorder(scenario), meta: map[string]*jrJobMeta{},
		realToAbs: map[string]string{}, ownerIndex: 1,
	}
	for _, abs := range []string{"j1", "j2"} {
		d.meta[abs] = &jrJobMeta{abs: abs, run: "none", end: "none"}
	}
	d.hook = &jrHookStore{inner: d.store, d: d}
	d.runner = NewRunner(d.hook, d.target, WithClock(d.clock.Now), WithOwner("mgr-1"))
	init := d.state()
	want := jrModelInit()
	if init != want {
		tb.Fatalf("initial projected state = %+v, want %+v", init, want)
	}
	jrAssertInvariants(tb, "init", init)
	d.modelState = init
	d.rec.record(nil, init)
	return d
}

func (d *jrDriver) ownerTokenOf(run string) string {
	switch run {
	case "mgr-1":
		return "m1"
	case "mgr-2":
		return "m2"
	case "mgr-3":
		return "m3"
	default:
		d.tb.Fatalf("unknown run owner %q", run)
		return ""
	}
}

func (d *jrDriver) ownerToken() string {
	return d.ownerTokenOf(d.runner.Owner())
}

func (d *jrDriver) state() jrTraceState {
	d.tb.Helper()
	st := jrTraceState{
		RunnerEnabled: d.runner.Enabled(),
		Gen:           d.gen,
		GenActive:     d.genActive,
		Declared:      d.declared,
		Owner:         d.ownerToken(),
		LeaseSeq:      d.leaseSeq,
		FencedOnce:    d.fencedOnce,
	}
	now := d.clock.Now()
	for idx, abs := range []string{"j1", "j2"} {
		meta := d.meta[abs]
		if meta.realID == "" {
			jrSetState(&st, idx, "none")
			jrSetRun(&st, idx, "none")
			jrSetEnd(&st, idx, meta.end)
			jrSetRetried(&st, idx, meta.retried)
			continue
		}
		raw, ok := d.store.StoredJobState(jrFormalExt, jrFormalQueue, meta.realID)
		if !ok {
			d.tb.Fatalf("stored job %s missing for %s", meta.realID, abs)
		}
		var state string
		switch raw {
		case "pending":
			view, ok := d.store.InspectJob(jrFormalExt, jrFormalQueue, meta.realID, now)
			if !ok {
				d.tb.Fatalf("inspect job %s missing", meta.realID)
			}
			if view.NotBefore <= now.UnixMilli() {
				state = "pending_due"
			} else {
				state = "pending_future"
			}
		case "leased":
			state = "leased"
		case "unknown":
			state = "unknown"
		case "completed":
			state = "completed"
		default:
			d.tb.Fatalf("unexpected stored state %q for %s", raw, abs)
		}
		jrSetState(&st, idx, state)
		if state == "leased" {
			jrSetLease(&st, idx, meta.lease)
			jrSetRun(&st, idx, meta.run)
			jrSetSlot(&st, idx, meta.slot)
			jrSetClaimGen(&st, idx, meta.claimGen)
		} else {
			jrSetLease(&st, idx, 0)
			jrSetRun(&st, idx, "none")
			jrSetSlot(&st, idx, false)
			if state == "pending_due" || state == "pending_future" || state == "none" {
				jrSetClaimGen(&st, idx, 0)
			} else {
				jrSetClaimGen(&st, idx, meta.claimGen)
			}
		}
		if state == "completed" {
			jrSetDoneGen(&st, idx, meta.doneGen)
		} else {
			jrSetDoneGen(&st, idx, 0)
		}
		jrSetEnd(&st, idx, meta.end)
		jrSetRetried(&st, idx, meta.retried)
	}
	return st
}

func (d *jrDriver) emit(actions []string, st jrTraceState) {
	d.tb.Helper()
	var combined []string
	for j := 0; j < 2; j++ {
		if jrGetState(d.modelState, j) == "pending_future" && jrGetState(st, j) == "pending_due" {
			combined = append(combined, "ClockAdvance")
		}
	}
	combined = append(combined, actions...)
	candidates := jrModelAdvance(d.modelState, combined)
	matched := false
	for _, cand := range candidates {
		if cand == st {
			matched = true
			break
		}
	}
	if !matched {
		d.tb.Fatalf("%s: observed state %+v is not reachable from model state %+v via actions %v (candidates=%+v)",
			d.scenario, st, d.modelState, combined, candidates)
	}
	for _, action := range combined {
		known := false
		for _, name := range jrFormalRequiredActions {
			if action == name {
				known = true
				break
			}
		}
		if !known {
			d.tb.Fatalf("%s: action %q is not modeled in JobRunner.tla", d.scenario, action)
		}
	}
	d.modelState = st
	jrAssertInvariants(d.tb, fmt.Sprintf("%s seq %d actions %v", d.scenario, len(d.rec.rows), combined), st)
	d.rec.record(combined, st)
	d.emitted++
}

func (d *jrDriver) enableRunner() {
	d.tb.Helper()
	if d.runner.Enabled() {
		d.tb.Fatal("enableRunner while enabled")
	}
	d.runner.SetEnabled(true)
	d.emit([]string{"EnableRunner"}, d.state())
}

func (d *jrDriver) disableRunner() {
	d.tb.Helper()
	if !d.runner.Enabled() {
		d.tb.Fatal("disableRunner while disabled")
	}
	d.runner.SetEnabled(false)
	d.genActive = false
	d.emit([]string{"DisableRunner"}, d.state())
}

func (d *jrDriver) enableExtension() {
	d.tb.Helper()
	if !d.runner.Enabled() || d.gen >= 2 {
		d.tb.Fatalf("enableExtension precondition failed: enabled=%v gen=%d", d.runner.Enabled(), d.gen)
	}
	if _, err := d.runner.EnableExtension(jrFormalExt); err != nil {
		d.tb.Fatalf("EnableExtension: %v", err)
	}
	d.gen++
	d.genActive = true
	d.emit([]string{"EnableExtension"}, d.state())
}

func (d *jrDriver) disableExtension() {
	d.tb.Helper()
	if !d.genActive {
		d.tb.Fatal("disableExtension without active generation")
	}
	d.runner.DisableExtension(jrFormalExt)
	d.genActive = false
	d.emit([]string{"DisableExtension"}, d.state())
}

func (d *jrDriver) declareQueue() {
	d.tb.Helper()
	if d.declared {
		d.tb.Fatal("declareQueue twice")
	}
	decl, err := NewQueueDeclaration(jrFormalExt, jrFormalQueue, true, jrFormalLeaseSeconds, jrFormalMaxConc, TargetHubOnCall)
	if err != nil {
		d.tb.Fatalf("NewQueueDeclaration: %v", err)
	}
	if err := d.runner.DeclareQueue(decl); err != nil {
		d.tb.Fatalf("DeclareQueue: %v", err)
	}
	d.declared = true
	d.emit([]string{"DeclareQueue"}, d.state())
}

func (d *jrDriver) enqueue(abs string, due bool) {
	d.tb.Helper()
	notBefore := d.clock.Now().UnixMilli()
	if !due {
		notBefore = d.clock.Now().Add(10 * time.Second).UnixMilli()
	}
	d.enqueueAt(abs, notBefore)
}

func (d *jrDriver) enqueueAt(abs string, notBefore int64) {
	d.tb.Helper()
	meta := d.meta[abs]
	if meta.realID != "" {
		d.tb.Fatalf("enqueue %s twice", abs)
	}
	now := d.clock.Now()
	id, err := d.store.Enqueue(context.Background(), jrFormalExt, jrFormalQueue, "jr-"+abs, []byte("payload-"+abs), notBefore, now)
	if err != nil {
		d.tb.Fatalf("Enqueue(%s): %v", abs, err)
	}
	meta.realID = id
	meta.dedup = "jr-" + abs
	meta.lease = 0
	meta.run = "none"
	meta.claimGen = 0
	meta.doneGen = 0
	meta.end = "none"
	meta.slot = false
	meta.claimed = nil
	d.realToAbs[id] = abs
	d.emit([]string{"Enqueue"}, d.state())
}

func (d *jrDriver) setScript(abs string, fn jrScript) {
	d.target.mu.Lock()
	defer d.target.mu.Unlock()
	key := "jr-" + abs
	if fn == nil {
		delete(d.target.scripts, key)
		return
	}
	d.target.scripts[key] = fn
}

func (d *jrDriver) setAllScripts(fn jrScript) {
	d.setScript("j1", fn)
	d.setScript("j2", fn)
}

func (d *jrDriver) runOnce() (int, error) {
	d.tb.Helper()
	before := d.emitted
	n, err := d.runner.RunOnce(context.Background())
	if d.emitted == before {
		if err != nil || n != 0 {
			d.tb.Fatalf("RunOnce made no recorded transition but returned (%d, %v)", n, err)
		}
		st := d.state()
		if jrClaimEnabled(st) {
			d.tb.Fatalf("RunOnce refused while the model claim guard is enabled: %+v", st)
		}
		d.emit([]string{"ClaimRefused"}, st)
	}
	return n, err
}

func (d *jrDriver) staleOutcome(abs string) {
	d.tb.Helper()
	meta := d.meta[abs]
	if meta.claimed == nil {
		d.tb.Fatalf("staleOutcome(%s) without prior claim", abs)
	}
	before := d.state()
	if before.J1State == "leased" && abs == "j1" || before.J2State == "leased" && abs == "j2" {
		d.tb.Fatalf("staleOutcome(%s) on a live leased job", abs)
	}
	err := d.store.Settle(context.Background(), *meta.claimed, AckOutcome(), d.clock.Now())
	if err == nil {
		d.tb.Fatalf("staleOutcome(%s) unexpectedly succeeded", abs)
	}
	if after := d.state(); after != before {
		d.tb.Fatalf("staleOutcome(%s) changed state: before=%+v after=%+v", abs, before, after)
	}
	d.emit([]string{"StaleOutcome"}, d.state())
}

func (d *jrDriver) leaseExpire(abs string) {
	d.tb.Helper()
	meta := d.meta[abs]
	if meta.claimed == nil {
		d.tb.Fatalf("leaseExpire(%s) without prior claim", abs)
	}
	st := d.state()
	if (abs == "j1" && st.J1State != "leased") || (abs == "j2" && st.J2State != "leased") {
		d.tb.Fatalf("leaseExpire(%s) on non-leased job: %+v", abs, st)
	}
	d.clock.Advance(time.Duration(jrFormalLeaseSeconds+1) * time.Second)
	err := d.store.Settle(context.Background(), *meta.claimed, AckOutcome(), d.clock.Now())
	if !errors.Is(err, storage.ErrStale) {
		d.tb.Fatalf("leaseExpire(%s) Settle error = %v, want ErrStale", abs, err)
	}
	raw, ok := d.store.StoredJobState(jrFormalExt, jrFormalQueue, meta.realID)
	if !ok || raw != "unknown" {
		d.tb.Fatalf("leaseExpire(%s) stored state = (%q, %v), want unknown", abs, raw, ok)
	}
	if meta.end == "none" {
		meta.end = "expired"
	}
	meta.lease = 0
	meta.run = "none"
	meta.doneGen = 0
	meta.slot = false
	d.emit([]string{"LeaseExpire"}, d.state())
}

func (d *jrDriver) fencePreviousRuns() {
	d.tb.Helper()
	owner := d.ownerToken()
	var convert []string
	for _, abs := range []string{"j1", "j2"} {
		meta := d.meta[abs]
		if meta.realID == "" {
			continue
		}
		raw, ok := d.store.StoredJobState(jrFormalExt, jrFormalQueue, meta.realID)
		if ok && raw == "leased" && meta.run != owner {
			convert = append(convert, abs)
		}
	}
	if d.fencedOnce && len(convert) == 0 {
		d.tb.Fatal("fencePreviousRuns when already fenced with no foreign lease")
	}
	if err := d.runner.FencePreviousRuns(context.Background(), jrFormalExt); err != nil {
		d.tb.Fatalf("FencePreviousRuns: %v", err)
	}
	for _, abs := range convert {
		meta := d.meta[abs]
		raw, ok := d.store.StoredJobState(jrFormalExt, jrFormalQueue, meta.realID)
		if !ok || raw != "unknown" {
			d.tb.Fatalf("fencePreviousRuns: job %s stored state = (%q, %v), want unknown", abs, raw, ok)
		}
		if meta.end == "none" {
			meta.end = "unknown"
		}
		meta.lease = 0
		meta.run = "none"
		meta.doneGen = 0
		meta.slot = false
	}
	d.fencedOnce = true
	d.emit([]string{"FencePreviousRuns"}, d.state())
}

func (d *jrDriver) restart() {
	d.tb.Helper()
	if d.ownerToken() == "m3" {
		d.tb.Fatal("restart past owner bound m3")
	}
	snap, err := d.store.Snapshot(jrFormalExt)
	if err != nil {
		d.tb.Fatalf("Snapshot: %v", err)
	}
	newStore := NewStateStore()
	if err := newStore.Restore(jrFormalExt, snap); err != nil {
		d.tb.Fatalf("Restore: %v", err)
	}
	d.hook.detached = true
	d.ownerIndex++
	d.store = newStore
	d.hook = &jrHookStore{inner: newStore, d: d}
	d.runner = NewRunner(d.hook, d.target, WithClock(d.clock.Now), WithOwner(fmt.Sprintf("mgr-%d", d.ownerIndex)))
	d.genActive = false
	d.declared = false
	d.fencedOnce = false
	for _, abs := range []string{"j1", "j2"} {
		d.meta[abs].slot = false
	}
	d.emit([]string{"Restart"}, d.state())
}

func (d *jrDriver) absForID(id string) string {
	return d.realToAbs[id]
}

type jrHookStore struct {
	inner      *StateStore
	d          *jrDriver
	detached   bool
	afterClaim func(ClaimedJob)
}

func (s *jrHookStore) NextPendingDue(ctx context.Context, ext contract.ModuleExtensionID, key string) (time.Time, bool, error) {
	return s.inner.NextPendingDue(ctx, ext, key)
}

func (s *jrHookStore) ClaimDue(ctx context.Context, ext contract.ModuleExtensionID, key, ownerRun string, leaseSeconds int, now time.Time) (ClaimedJob, bool, error) {
	d := s.d
	before := map[string]string{}
	for _, abs := range []string{"j1", "j2"} {
		meta := d.meta[abs]
		if meta.realID == "" {
			continue
		}
		if raw, ok := s.inner.StoredJobState(ext, key, meta.realID); ok {
			before[abs] = raw
		}
	}
	claimed, ok, err := s.inner.ClaimDue(ctx, ext, key, ownerRun, leaseSeconds, now)
	if s.detached {
		return claimed, ok, err
	}
	if err != nil {
		return claimed, ok, err
	}
	var actions []string
	for _, abs := range []string{"j1", "j2"} {
		meta := d.meta[abs]
		if meta.realID == "" {
			continue
		}
		raw, exists := s.inner.StoredJobState(ext, key, meta.realID)
		if exists && before[abs] == "leased" && raw == "unknown" && meta.end == "none" {
			meta.end = "expired"
			meta.lease = 0
			meta.run = "none"
			meta.doneGen = 0
			meta.slot = false
			actions = append(actions, "LeaseExpire")
		}
	}
	if ok {
		abs := d.absForID(claimed.Job().ID)
		if abs == "" {
			d.tb.Fatalf("claimed unknown job %q", claimed.Job().ID)
		}
		meta := d.meta[abs]
		d.leaseSeq++
		meta.lease = d.leaseSeq
		meta.run = d.ownerTokenOf(claimed.Run())
		meta.claimGen = d.gen
		meta.doneGen = 0
		meta.slot = true
		token := claimed
		meta.claimed = &token
		actions = append(actions, "Claim")
	}
	if len(actions) > 0 {
		d.emit(actions, d.state())
	}
	if ok && d.afterClaim != nil {
		fn := d.afterClaim
		d.afterClaim = nil
		fn(claimed)
	}
	return claimed, ok, err
}

func (s *jrHookStore) Settle(ctx context.Context, claimed ClaimedJob, outcome Outcome, now time.Time) error {
	err := s.inner.Settle(ctx, claimed, outcome, now)
	if s.detached {
		return err
	}
	d := s.d
	abs := d.absForID(claimed.Job().ID)
	if abs == "" {
		d.tb.Fatalf("Settle unknown job %q", claimed.Job().ID)
	}
	meta := d.meta[abs]
	raw, ok := d.store.StoredJobState(jrFormalExt, jrFormalQueue, meta.realID)
	if !ok {
		d.tb.Fatalf("Settle: stored job %s missing", abs)
	}
	switch raw {
	case "completed":
		if meta.end == "completed" {
			return err
		}
		if meta.end != "none" {
			d.tb.Fatalf("Settle completed job %s with prior end %q", abs, meta.end)
		}
		meta.end = "completed"
		meta.doneGen = d.gen
		meta.lease = 0
		meta.run = "none"
		meta.slot = false
		d.emit([]string{"Ack"}, d.state())
	case "pending":
		if meta.end != "none" {
			d.tb.Fatalf("Settle pending job %s with prior end %q", abs, meta.end)
		}
		meta.retried = true
		meta.lease = 0
		meta.run = "none"
		meta.claimGen = 0
		meta.doneGen = 0
		meta.slot = false
		d.emit([]string{"Retry"}, d.state())
	case "unknown":
		if meta.end != "none" {
			return err
		}
		action := "DeadLetter"
		switch {
		case claimed.Job().LeaseUntil <= now.UnixMilli():
			meta.end = "expired"
			action = "LeaseExpire"
		case !(d.runner.Enabled() && d.genActive && meta.claimGen == d.gen):
			meta.end = "fenced"
			action = "FencedOutcome"
		default:
			meta.end = "unknown"
		}
		meta.lease = 0
		meta.run = "none"
		meta.doneGen = 0
		meta.slot = false
		d.emit([]string{action}, d.state())
	case "leased":
		d.tb.Fatalf("Settle left job %s leased (err=%v outcome=%+v)", abs, err, outcome)
	default:
		d.tb.Fatalf("Settle job %s unexpected stored state %q", abs, raw)
	}
	return err
}

func (s *jrHookStore) ReleaseUnstarted(ctx context.Context, claimed ClaimedJob, now time.Time) error {
	err := s.inner.ReleaseUnstarted(ctx, claimed, now)
	if s.detached {
		return err
	}
	d := s.d
	abs := d.absForID(claimed.Job().ID)
	if abs == "" {
		d.tb.Fatalf("ReleaseUnstarted unknown job %q", claimed.Job().ID)
	}
	meta := d.meta[abs]
	raw, ok := d.store.StoredJobState(jrFormalExt, jrFormalQueue, meta.realID)
	if !ok {
		d.tb.Fatalf("ReleaseUnstarted: stored job %s missing", abs)
	}
	switch raw {
	case "pending":
		if err != nil {
			d.tb.Fatalf("ReleaseUnstarted job %s pending with err=%v", abs, err)
		}
		meta.lease = 0
		meta.run = "none"
		meta.claimGen = 0
		meta.doneGen = 0
		meta.slot = false
		d.emit([]string{"ReleaseUnstarted"}, d.state())
	case "unknown":
		if meta.end == "none" {
			meta.end = "expired"
		}
		meta.lease = 0
		meta.run = "none"
		meta.doneGen = 0
		meta.slot = false
		d.emit([]string{"LeaseExpire"}, d.state())
	default:
		d.tb.Fatalf("ReleaseUnstarted job %s unexpected stored state %q (err=%v)", abs, raw, err)
	}
	return err
}

func (s *jrHookStore) FenceRun(ctx context.Context, ext contract.ModuleExtensionID, activeRun string) error {
	return s.inner.FenceRun(ctx, ext, activeRun)
}

func jrScriptAck() jrScript {
	return func(context.Context, ClaimedJob) (Outcome, error) {
		return AckOutcome(), nil
	}
}

func jrScriptRetry(d *jrDriver) jrScript {
	return func(context.Context, ClaimedJob) (Outcome, error) {
		return RetryOutcome(d.clock.Now().Add(10 * time.Second).UnixMilli()), nil
	}
}

func jrScriptRetryDueOnce(d *jrDriver) jrScript {
	calls := 0
	return func(context.Context, ClaimedJob) (Outcome, error) {
		calls++
		if calls == 1 {
			return RetryOutcome(d.clock.Now().UnixMilli()), nil
		}
		return AckOutcome(), nil
	}
}

func jrScriptDeadLetter() jrScript {
	return func(context.Context, ClaimedJob) (Outcome, error) {
		return UnknownOutcome(), nil
	}
}

func jrScriptExpire(d *jrDriver) jrScript {
	return func(context.Context, ClaimedJob) (Outcome, error) {
		d.clock.Advance(time.Duration(jrFormalLeaseSeconds+1) * time.Second)
		return AckOutcome(), nil
	}
}

func jrScenarioAckAndStale(t *testing.T, d *jrDriver) {
	d.enableRunner()
	d.enableExtension()
	d.declareQueue()
	d.enqueue("j1", true)
	d.setScript("j1", jrScriptAck())
	if n, err := d.runOnce(); err != nil || n != 1 {
		t.Fatalf("ack RunOnce = (%d, %v), want (1, nil)", n, err)
	}
	d.staleOutcome("j1")
	if n, err := d.runOnce(); err != nil || n != 0 {
		t.Fatalf("post-ack RunOnce = (%d, %v), want (0, nil)", n, err)
	}
}

func jrScenarioRetryDueAndAck(t *testing.T, d *jrDriver) {
	d.enableRunner()
	d.enableExtension()
	d.declareQueue()
	d.enqueue("j1", true)
	d.setScript("j1", jrScriptRetry(d))
	if n, err := d.runOnce(); err != nil || n != 1 {
		t.Fatalf("retry RunOnce = (%d, %v), want (1, nil)", n, err)
	}
	d.staleOutcome("j1")
	d.clock.Advance(10 * time.Second)
	d.emit(nil, d.state())
	d.setScript("j1", jrScriptAck())
	if n, err := d.runOnce(); err != nil || n != 1 {
		t.Fatalf("due retry RunOnce = (%d, %v), want (1, nil)", n, err)
	}
}

func jrScenarioRetryImmediateDueAndAck(t *testing.T, d *jrDriver) {
	d.enableRunner()
	d.enableExtension()
	d.declareQueue()
	d.enqueue("j1", true)
	tick := d.clock.Now()
	d.setScript("j1", jrScriptRetryDueOnce(d))
	if n, err := d.runOnce(); err != nil || n != 2 {
		t.Fatalf("immediate retry RunOnce = (%d, %v), want (2, nil)", n, err)
	}
	if !d.clock.Now().Equal(tick) {
		t.Fatalf("immediate retry advanced clock to %v, want same tick %v", d.clock.Now(), tick)
	}
	meta := d.meta["j1"]
	view, ok := d.store.InspectJob(jrFormalExt, jrFormalQueue, meta.realID, d.clock.Now())
	if !ok {
		t.Fatalf("immediate retry job %s missing", meta.realID)
	}
	if view.State != "completed" || view.Attempts != 2 {
		t.Fatalf("immediate retry job = state=%s attempts=%d, want completed attempts=2", view.State, view.Attempts)
	}
}

func jrScenarioDeadLetterAndStale(t *testing.T, d *jrDriver) {
	d.enableRunner()
	d.enableExtension()
	d.declareQueue()
	d.enqueue("j1", true)
	d.setScript("j1", jrScriptDeadLetter())
	if n, err := d.runOnce(); err != nil || n != 1 {
		t.Fatalf("dead letter RunOnce = (%d, %v), want (1, nil)", n, err)
	}
	d.staleOutcome("j1")
	d.enqueue("j2", true)
	d.setScript("j2", func(context.Context, ClaimedJob) (Outcome, error) {
		return UnknownOutcome(), errors.New("dispatch failed after send")
	})
	if n, err := d.runOnce(); err == nil || n != 1 {
		t.Fatalf("dispatch error RunOnce = (%d, %v), want (1, error)", n, err)
	}
}

func jrScenarioLeaseExpiry(t *testing.T, d *jrDriver) {
	d.enableRunner()
	d.enableExtension()
	d.declareQueue()
	d.enqueue("j1", true)
	d.setScript("j1", jrScriptExpire(d))
	if n, err := d.runOnce(); !errors.Is(err, storage.ErrStale) || n != 1 {
		t.Fatalf("expired dispatch RunOnce = (%d, %v), want (1, ErrStale)", n, err)
	}
	d.staleOutcome("j1")
	if n, err := d.runOnce(); err != nil || n != 0 {
		t.Fatalf("post-expiry RunOnce = (%d, %v), want (0, nil)", n, err)
	}
}

func jrScenarioDisableFencesUnstarted(t *testing.T, d *jrDriver) {
	d.enableRunner()
	d.enableExtension()
	d.declareQueue()
	d.enqueue("j1", true)
	d.afterClaim = func(ClaimedJob) { d.disableExtension() }
	if n, err := d.runOnce(); err != nil || n != 0 {
		t.Fatalf("fenced-before-start RunOnce = (%d, %v), want (0, nil)", n, err)
	}
	d.enableExtension()
	d.setScript("j1", jrScriptAck())
	if n, err := d.runOnce(); err != nil || n != 1 {
		t.Fatalf("re-enabled RunOnce = (%d, %v), want (1, nil)", n, err)
	}
}

func jrScenarioEnableGenerationFence(t *testing.T, d *jrDriver) {
	d.enableRunner()
	d.enableExtension()
	d.declareQueue()
	d.enqueue("j1", true)
	d.setScript("j1", func(context.Context, ClaimedJob) (Outcome, error) {
		d.enableExtension()
		return AckOutcome(), nil
	})
	if n, err := d.runOnce(); err != nil || n != 1 {
		t.Fatalf("generation-replaced RunOnce = (%d, %v), want (1, nil)", n, err)
	}
	d.staleOutcome("j1")
}

func jrScenarioDisableRunnerFencesInflight(t *testing.T, d *jrDriver) {
	d.enableRunner()
	d.enableExtension()
	d.declareQueue()
	d.enqueue("j1", true)
	d.setScript("j1", func(context.Context, ClaimedJob) (Outcome, error) {
		d.disableRunner()
		return AckOutcome(), nil
	})
	if n, err := d.runOnce(); err != nil || n != 1 {
		t.Fatalf("runner-disabled RunOnce = (%d, %v), want (1, nil)", n, err)
	}
}

func jrScenarioRestartFencePreviousRuns(t *testing.T, d *jrDriver) {
	d.enableRunner()
	d.enableExtension()
	d.declareQueue()
	d.enqueue("j1", true)
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	d.setScript("j1", func(context.Context, ClaimedJob) (Outcome, error) {
		once.Do(func() { close(started) })
		<-release
		return AckOutcome(), nil
	})
	type runResult struct {
		n   int
		err error
	}
	done := make(chan runResult, 1)
	go func() {
		n, err := d.runOnce()
		done <- runResult{n: n, err: err}
	}()
	<-started
	d.restart()
	close(release)
	<-done
	d.fencePreviousRuns()
	d.enableRunner()
	d.enableExtension()
	d.declareQueue()
	d.enqueue("j2", true)
	d.setScript("j2", jrScriptAck())
	if n, err := d.runOnce(); err != nil || n != 1 {
		t.Fatalf("post-restart RunOnce = (%d, %v), want (1, nil)", n, err)
	}
}

func jrScenarioConcurrencyBoundAndRefusal(t *testing.T, d *jrDriver) {
	d.enableRunner()
	d.enableExtension()
	d.declareQueue()
	d.enqueue("j1", true)
	// Give j2 an earlier due deadline than j1 so the tied pending_due
	// projection has a deterministic claim order independent of random job IDs.
	d.enqueueAt("j2", d.clock.Now().Add(-time.Millisecond).UnixMilli())
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	d.setScript("j2", func(context.Context, ClaimedJob) (Outcome, error) {
		once.Do(func() { close(started) })
		<-release
		return AckOutcome(), nil
	})
	type runResult struct {
		n   int
		err error
	}
	done := make(chan runResult, 1)
	go func() {
		n, err := d.runOnce()
		done <- runResult{n: n, err: err}
	}()
	<-started
	if n, err := d.runOnce(); err != nil || n != 0 {
		t.Fatalf("concurrent refusal RunOnce = (%d, %v), want (0, nil)", n, err)
	}
	close(release)
	res := <-done
	if res.err != nil || res.n != 2 {
		t.Fatalf("first RunOnce = (%d, %v), want (2, nil)", res.n, res.err)
	}
	if calls := d.target.callSnapshot(); len(calls) != 2 {
		t.Fatalf("target calls = %d, want 2", len(calls))
	}
}

// TestFormalTraceExport drives deterministic critical scenarios through the
// real jobrunner Runner, StateStore and hostmodule guard, checking every
// checkpoint against the exact JobRunner.tla transition relation and safety
// invariants. Setting JOBRUNNER_EXPORT_TRACES=1 or JOBRUNNER_TRACE_DIR writes
// the JSONL traces; otherwise nothing is written.
func TestFormalTraceExport(t *testing.T) {
	scenarios := []struct {
		name string
		run  func(*testing.T, *jrDriver)
	}{
		{"ack_and_stale_outcome", jrScenarioAckAndStale},
		{"retry_due_and_ack", jrScenarioRetryDueAndAck},
		{"retry_immediate_due_and_ack", jrScenarioRetryImmediateDueAndAck},
		{"dead_letter_and_stale_outcome", jrScenarioDeadLetterAndStale},
		{"lease_expiry_no_replay", jrScenarioLeaseExpiry},
		{"disable_fences_unstarted", jrScenarioDisableFencesUnstarted},
		{"enable_generation_fence", jrScenarioEnableGenerationFence},
		{"disable_runner_fences_inflight", jrScenarioDisableRunnerFencesInflight},
		{"restart_fence_previous_runs", jrScenarioRestartFencePreviousRuns},
		{"concurrency_bound_and_refusal", jrScenarioConcurrencyBoundAndRefusal},
	}
	outDir := strings.TrimSpace(os.Getenv("JOBRUNNER_TRACE_DIR"))
	if outDir == "" && os.Getenv("JOBRUNNER_EXPORT_TRACES") == "1" {
		outDir = filepath.Join("..", "..", "..", "..", "spec", "formal", "jobrunner", "traces")
	}
	totalCoverage := map[string]int{}
	for _, scenario := range scenarios {
		t.Run(scenario.name, func(t *testing.T) {
			d := newJRDriver(t, scenario.name)
			scenario.run(t, d)
			if len(d.rec.rows) < 2 {
				t.Fatalf("scenario recorded %d checkpoints, want at least 2", len(d.rec.rows))
			}
			for action, count := range d.rec.coverage {
				totalCoverage[action] += count
			}
			if outDir != "" {
				if err := d.rec.writeFile(outDir, scenario.name); err != nil {
					t.Fatalf("write trace: %v", err)
				}
			}
		})
	}
	for _, action := range jrFormalRequiredActions {
		if totalCoverage[action] == 0 {
			t.Fatalf("modeled action %q was never exercised by the real jobrunner code", action)
		}
	}
}

func jrRapidOps(d *jrDriver) []string {
	st := d.state()
	ops := []string{}
	if !st.RunnerEnabled {
		ops = append(ops, "enableRunner")
	} else {
		ops = append(ops, "disableRunner")
	}
	if st.RunnerEnabled && st.Gen < 2 {
		ops = append(ops, "enableExtension")
	}
	if st.GenActive {
		ops = append(ops, "disableExtension")
	}
	if !st.Declared {
		ops = append(ops, "declareQueue")
	}
	for j := 0; j < 2; j++ {
		if jrGetState(st, j) == "none" {
			name := fmt.Sprintf("j%d", j+1)
			ops = append(ops, "enqueueDue:"+name, "enqueueFuture:"+name)
		}
	}
	if st.J1State == "pending_future" || st.J2State == "pending_future" {
		ops = append(ops, "clockAdvance")
	}
	canClaim := jrClaimEnabled(st)
	dueCount := 0
	for j := 0; j < 2; j++ {
		if jrGetState(st, j) == "pending_due" {
			dueCount++
		}
	}
	if canClaim && st.LeaseSeq+dueCount <= 4 {
		ops = append(ops,
			"claimAck", "claimRetry", "claimDeadLetter", "claimExpire",
			"claimDisableBeforeInvoke", "claimDisableAfterInvoke", "claimDisableRunnerAfterInvoke",
		)
		if st.Gen < 2 {
			ops = append(ops, "claimEnableReplacement")
		}
		if st.LeaseSeq+dueCount+1 <= 4 {
			ops = append(ops, "claimRetryDue")
		}
		if st.Owner != "m3" && dueCount == 1 {
			ops = append(ops, "restartInflight")
		}
	}
	if !canClaim && st.LeaseSeq < 4 {
		ops = append(ops, "runOnce")
	}
	foreign := false
	for j := 0; j < 2; j++ {
		if jrGetState(st, j) == "leased" && jrGetRun(st, j) != st.Owner {
			foreign = true
		}
	}
	if !st.FencedOnce || foreign {
		ops = append(ops, "fencePreviousRuns")
	}
	for j := 0; j < 2; j++ {
		if jrGetState(st, j) != "none" && jrGetState(st, j) != "leased" {
			name := fmt.Sprintf("j%d", j+1)
			if d.meta[name].claimed != nil {
				ops = append(ops, "staleOutcome")
				break
			}
		}
	}
	for j := 0; j < 2; j++ {
		if jrGetState(st, j) == "leased" && !jrGetSlot(st, j) {
			if d.meta[fmt.Sprintf("j%d", j+1)].claimed != nil {
				ops = append(ops, "leaseExpire")
				break
			}
		}
	}
	if st.Owner != "m3" {
		ops = append(ops, "restart")
	}
	return ops
}

func jrRunRapidOp(tb jrTB, d *jrDriver, op string) {
	tb.Helper()
	switch {
	case op == "enableRunner":
		d.enableRunner()
	case op == "disableRunner":
		d.disableRunner()
	case op == "enableExtension":
		d.enableExtension()
	case op == "disableExtension":
		d.disableExtension()
	case op == "declareQueue":
		d.declareQueue()
	case strings.HasPrefix(op, "enqueueDue:"):
		d.enqueue(strings.TrimPrefix(op, "enqueueDue:"), true)
	case strings.HasPrefix(op, "enqueueFuture:"):
		d.enqueue(strings.TrimPrefix(op, "enqueueFuture:"), false)
	case op == "clockAdvance":
		d.clock.Advance(10 * time.Second)
		d.emit(nil, d.state())
	case op == "claimAck":
		d.setAllScripts(jrScriptAck())
		if n, err := d.runOnce(); err != nil || n < 1 {
			tb.Fatalf("claimAck RunOnce = (%d, %v), want (>=1, nil)", n, err)
		}
	case op == "claimRetry":
		d.setAllScripts(jrScriptRetry(d))
		if n, err := d.runOnce(); err != nil || n < 1 {
			tb.Fatalf("claimRetry RunOnce = (%d, %v), want (>=1, nil)", n, err)
		}
	case op == "claimRetryDue":
		d.setAllScripts(jrScriptRetryDueOnce(d))
		if n, err := d.runOnce(); err != nil || n < 2 {
			tb.Fatalf("claimRetryDue RunOnce = (%d, %v), want (>=2, nil)", n, err)
		}
	case op == "claimDeadLetter":
		d.setAllScripts(jrScriptDeadLetter())
		if n, err := d.runOnce(); err != nil || n < 1 {
			tb.Fatalf("claimDeadLetter RunOnce = (%d, %v), want (>=1, nil)", n, err)
		}
	case op == "claimExpire":
		d.setAllScripts(jrScriptExpire(d))
		if n, err := d.runOnce(); !errors.Is(err, storage.ErrStale) || n < 1 {
			tb.Fatalf("claimExpire RunOnce = (%d, %v), want (>=1, ErrStale)", n, err)
		}
	case op == "claimDisableBeforeInvoke":
		d.setAllScripts(jrScriptAck())
		d.afterClaim = func(ClaimedJob) { d.disableExtension() }
		if n, err := d.runOnce(); err != nil || n != 0 {
			tb.Fatalf("claimDisableBeforeInvoke RunOnce = (%d, %v), want (0, nil)", n, err)
		}
	case op == "claimDisableAfterInvoke":
		d.setAllScripts(func(context.Context, ClaimedJob) (Outcome, error) {
			d.disableExtension()
			return AckOutcome(), nil
		})
		if n, err := d.runOnce(); err != nil || n != 1 {
			tb.Fatalf("claimDisableAfterInvoke RunOnce = (%d, %v), want (1, nil)", n, err)
		}
	case op == "claimDisableRunnerAfterInvoke":
		d.setAllScripts(func(context.Context, ClaimedJob) (Outcome, error) {
			d.disableRunner()
			return AckOutcome(), nil
		})
		if n, err := d.runOnce(); err != nil || n != 1 {
			tb.Fatalf("claimDisableRunnerAfterInvoke RunOnce = (%d, %v), want (1, nil)", n, err)
		}
	case op == "claimEnableReplacement":
		d.setAllScripts(func(context.Context, ClaimedJob) (Outcome, error) {
			d.enableExtension()
			return AckOutcome(), nil
		})
		if n, err := d.runOnce(); err != nil || n != 1 {
			tb.Fatalf("claimEnableReplacement RunOnce = (%d, %v), want (1, nil)", n, err)
		}
	case op == "restartInflight":
		st := d.state()
		abs := ""
		for j := 0; j < 2; j++ {
			if jrGetState(st, j) == "pending_due" {
				abs = fmt.Sprintf("j%d", j+1)
			}
		}
		if abs == "" {
			tb.Fatal("restartInflight without a due job")
		}
		started := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		d.setAllScripts(func(context.Context, ClaimedJob) (Outcome, error) {
			once.Do(func() { close(started) })
			<-release
			return AckOutcome(), nil
		})
		done := make(chan error, 1)
		go func() {
			_, err := d.runOnce()
			done <- err
		}()
		<-started
		d.restart()
		close(release)
		if err := <-done; err != nil {
			tb.Fatalf("restartInflight old RunOnce error = %v", err)
		}
	case op == "runOnce":
		if _, err := d.runOnce(); err != nil {
			tb.Fatalf("runOnce error = %v", err)
		}
	case op == "fencePreviousRuns":
		d.fencePreviousRuns()
	case op == "staleOutcome":
		st := d.state()
		for j := 0; j < 2; j++ {
			if jrGetState(st, j) != "none" && jrGetState(st, j) != "leased" {
				abs := fmt.Sprintf("j%d", j+1)
				if d.meta[abs].claimed != nil {
					d.staleOutcome(abs)
					return
				}
			}
		}
		tb.Fatal("staleOutcome without candidate")
	case op == "leaseExpire":
		st := d.state()
		for j := 0; j < 2; j++ {
			if jrGetState(st, j) == "leased" && !jrGetSlot(st, j) {
				abs := fmt.Sprintf("j%d", j+1)
				if d.meta[abs].claimed != nil {
					d.leaseExpire(abs)
					return
				}
			}
		}
		tb.Fatal("leaseExpire without candidate")
	case op == "restart":
		d.restart()
	default:
		tb.Fatalf("unknown rapid op %q", op)
	}
}

func jrRunRetryBoundary(tb jrTB, d *jrDriver, job string, dueNow bool) {
	tb.Helper()
	if dueNow {
		tick := d.clock.Now()
		d.setScript(job, jrScriptRetryDueOnce(d))
		n, err := d.runOnce()
		if err != nil || n != 2 {
			tb.Fatalf("retry due-boundary RunOnce = (%d, %v), want (2, nil)", n, err)
		}
		if !d.clock.Now().Equal(tick) {
			tb.Fatalf("retry due-boundary advanced clock to %v, want same tick %v", d.clock.Now(), tick)
		}
		return
	}
	d.setScript(job, jrScriptRetry(d))
	if n, err := d.runOnce(); err != nil || n != 1 {
		tb.Fatalf("retry future-boundary RunOnce = (%d, %v), want (1, nil)", n, err)
	}
	d.clock.Advance(10 * time.Second)
	d.emit(nil, d.state())
	d.setScript(job, jrScriptAck())
	if n, err := d.runOnce(); err != nil || n != 1 {
		tb.Fatalf("retry future-boundary ack RunOnce = (%d, %v), want (1, nil)", n, err)
	}
}

// TestRapidJobRunnerTraceRefinement drives bounded rapid randomized
// interleavings through the real Runner and StateStore, checking every
// checkpoint against the exact model transition relation and safety
// invariants. A second bounded rapid phase exercises the retry deadline
// equality boundary (notBefore == now, immediate pending_due and same-tick
// reclaim) alongside future retries. When JOBRUNNER_RAPID_TRACE_DIR is set, a
// bounded sample of successful example traces is written there for independent
// validation by spec/formal/harness/trace_validator.py; ordinary go test
// writes nothing.
func TestRapidJobRunnerTraceRefinement(t *testing.T) {
	outDir := strings.TrimSpace(os.Getenv("JOBRUNNER_RAPID_TRACE_DIR"))
	example := 0
	exported := 0
	const maxExport = 8
	rapid.Check(t, func(rt *rapid.T) {
		example++
		scenario := fmt.Sprintf("rapid_%03d", example)
		d := newJRDriver(rt, scenario)
		rec := d.rec
		steps := rapid.IntRange(4, 26).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			ops := jrRapidOps(d)
			if len(ops) == 0 {
				break
			}
			op := rapid.SampledFrom(ops).Draw(rt, fmt.Sprintf("op%d", step))
			jrRunRapidOp(rt, d, op)
		}
		if outDir != "" && exported < maxExport && len(rec.rows) >= 6 {
			exported++
			if err := rec.writeFile(outDir, scenario); err != nil {
				rt.Fatalf("write rapid trace: %v", err)
			}
		}
	})

	retryExample := 0
	retryExported := 0
	retryDueNowHits := 0
	retryFutureHits := 0
	rapid.Check(t, func(rt *rapid.T) {
		retryExample++
		for _, dueNow := range []bool{false, true} {
			label := "future"
			if dueNow {
				label = "due"
			}
			job := rapid.SampledFrom([]string{"j1", "j2"}).Draw(rt, fmt.Sprintf("job_%s", label))
			initialDue := rapid.SampledFrom([]bool{true, false}).Draw(rt, fmt.Sprintf("initialDue_%s", label))
			scenario := fmt.Sprintf("rapid_retry_%s_%03d", label, retryExample)
			d := newJRDriver(rt, scenario)
			d.enableRunner()
			d.enableExtension()
			d.declareQueue()
			d.enqueue(job, initialDue)
			if !initialDue {
				d.clock.Advance(10 * time.Second)
				d.emit(nil, d.state())
			}
			jrRunRetryBoundary(rt, d, job, dueNow)
			if dueNow {
				retryDueNowHits++
			} else {
				retryFutureHits++
			}
			if outDir != "" && retryExported < 2 && len(d.rec.rows) >= 6 {
				retryExported++
				if err := d.rec.writeFile(outDir, scenario); err != nil {
					rt.Fatalf("write rapid retry trace: %v", err)
				}
			}
		}
	})
	if retryDueNowHits == 0 || retryFutureHits == 0 {
		t.Fatalf("rapid retry boundary coverage: future=%d due=%d, want both > 0",
			retryFutureHits, retryDueNowHits)
	}
}

// TestRetryMalformedDeadlinesFreezeLease pins the production boundary for
// malformed retry deadlines that the bounded TLA+ model keeps out of scope:
// storage.RetryDispatched rejects a notBefore before now or beyond the
// 24-hour bound with ErrInvalid while accepting both equality boundaries, and
// StateStore.Settle freezes an already-dispatched lease as unknown when a
// handler returns a malformed RetryOutcome so it is never left leased or
// replayed.
func TestRetryMalformedDeadlinesFreezeLease(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	const key = "queue/trace-retry-malformed"
	const id = "job-1"
	const run = "run-1"
	const lease = "lease-1"

	leasedState := func() storage.State {
		state := storage.NewState()
		state.Queues[key] = map[string]*storage.Job{
			id: {
				ID: id, Dedup: "dedup-1",
				Data:       base64.StdEncoding.EncodeToString([]byte("payload")),
				State:      "leased",
				NotBefore:  now.UnixMilli(),
				Attempts:   1,
				Lease:      lease,
				LeaseUntil: now.Add(30 * time.Second).UnixMilli(),
				Run:        run,
			},
		}
		return state
	}
	malformed := []struct {
		name      string
		notBefore int64
	}{
		{"before_now", now.UnixMilli() - 1},
		{"beyond_24h", now.Add(24*time.Hour).UnixMilli() + 1},
	}
	boundaries := []struct {
		name      string
		notBefore int64
	}{
		{"equal_now", now.UnixMilli()},
		{"equal_24h", now.Add(24 * time.Hour).UnixMilli()},
	}

	for _, tc := range malformed {
		t.Run("RetryDispatched/"+tc.name, func(t *testing.T) {
			state := leasedState()
			changed, err := storage.RetryDispatched(&state, key, id, lease, run, tc.notBefore, now)
			if changed || !errors.Is(err, storage.ErrInvalid) {
				t.Fatalf("RetryDispatched(notBefore=%d) = (%v, %v), want (false, ErrInvalid)", tc.notBefore, changed, err)
			}
			job := state.Queues[key][id]
			if job == nil || job.State != "leased" || job.Lease != lease || job.Run != run {
				t.Fatalf("malformed RetryDispatched mutated job to %+v, want unchanged live lease", job)
			}
		})
	}
	for _, tc := range boundaries {
		t.Run("RetryDispatched/"+tc.name, func(t *testing.T) {
			state := leasedState()
			changed, err := storage.RetryDispatched(&state, key, id, lease, run, tc.notBefore, now)
			if !changed || err != nil {
				t.Fatalf("RetryDispatched(notBefore=%d) = (%v, %v), want (true, nil)", tc.notBefore, changed, err)
			}
			job := state.Queues[key][id]
			if job == nil || job.State != "pending" || job.NotBefore != tc.notBefore || job.Lease != "" || job.Run != "" || job.LeaseUntil != 0 {
				t.Fatalf("boundary RetryDispatched job = %+v, want pending at %d with cleared lease", job, tc.notBefore)
			}
		})
	}

	for _, tc := range malformed {
		t.Run("Settle/"+tc.name, func(t *testing.T) {
			ext := contract.ModuleExtensionID("trace-retry-malformed")
			store := NewStateStore()
			jobID, err := store.Enqueue(ctx, ext, key, "dedup-"+tc.name, []byte("payload"), now.UnixMilli(), now)
			if err != nil {
				t.Fatalf("Enqueue: %v", err)
			}
			claimed, ok, err := store.ClaimDue(ctx, ext, key, run, jrFormalLeaseSeconds, now)
			if err != nil || !ok || claimed.Job().ID != jobID {
				t.Fatalf("ClaimDue = (id=%q, %v, %v), want id=%q claimed", claimed.Job().ID, ok, err, jobID)
			}
			err = store.Settle(ctx, claimed, RetryOutcome(tc.notBefore), now)
			if !errors.Is(err, storage.ErrInvalid) {
				t.Fatalf("Settle malformed retry = %v, want ErrInvalid", err)
			}
			raw, ok := store.StoredJobState(ext, key, jobID)
			if !ok || raw != "unknown" {
				t.Fatalf("stored state after malformed retry = (%q, %v), want (unknown, true)", raw, ok)
			}
			view, ok := store.InspectJob(ext, key, jobID, now)
			if !ok || view.State != "unknown" || view.Attempts != 1 {
				t.Fatalf("InspectJob after malformed retry = (%+v, %v), want unknown with 1 attempt", view, ok)
			}
			if _, ok, err := store.NextPendingDue(ctx, ext, key); err != nil || ok {
				t.Fatalf("NextPendingDue after malformed retry = (%v, %v), want (false, nil)", ok, err)
			}
		})
	}

	for _, tc := range boundaries {
		t.Run("Settle/"+tc.name, func(t *testing.T) {
			ext := contract.ModuleExtensionID("trace-retry-malformed")
			store := NewStateStore()
			jobID, err := store.Enqueue(ctx, ext, key, "dedup-"+tc.name, []byte("payload"), now.UnixMilli(), now)
			if err != nil {
				t.Fatalf("Enqueue: %v", err)
			}
			claimed, ok, err := store.ClaimDue(ctx, ext, key, run, jrFormalLeaseSeconds, now)
			if err != nil || !ok || claimed.Job().ID != jobID {
				t.Fatalf("ClaimDue = (id=%q, %v, %v), want id=%q claimed", claimed.Job().ID, ok, err, jobID)
			}
			if err := store.Settle(ctx, claimed, RetryOutcome(tc.notBefore), now); err != nil {
				t.Fatalf("Settle boundary retry = %v, want nil", err)
			}
			raw, ok := store.StoredJobState(ext, key, jobID)
			if !ok || raw != "pending" {
				t.Fatalf("stored state after boundary retry = (%q, %v), want (pending, true)", raw, ok)
			}
			view, ok := store.InspectJob(ext, key, jobID, now)
			if !ok || view.State != "pending" || view.NotBefore != tc.notBefore || view.Attempts != 1 {
				t.Fatalf("InspectJob after boundary retry = (%+v, %v), want pending at %d with 1 attempt", view, ok, tc.notBefore)
			}
		})
	}
}
