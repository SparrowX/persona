package rolepipeline

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A write can fail before leaving the hub, enter a device queue, or reach
// the transcript. Keep calls, queue entries and echo probes independent.
type reminderNode struct {
	*selfHealHost
	reply          proto.SessionSendReceipt
	writeErr       error
	echo           proto.SessionEchoState
	methods, keys  []string
	checks, writes int
	afterSubmit    func()
}

func (h *reminderNode) Save(ctx context.Context, p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
	saved, err := h.selfHealHost.Save(ctx, p, expected, now)
	if err == nil && h.afterSubmit != nil && len(saved.RecoveryOps) > 0 && saved.RecoveryOps[0].NudgeDispatching {
		h.afterSubmit()
		h.afterSubmit = nil
	}
	return saved, err
}

func (h *reminderNode) CheckRecovered(context.Context, assistantwire.RolePipelineStageSession) error {
	return nil
}
func (h *reminderNode) Call(_ context.Context, machine, method string, params, out any) error {
	if machine != "box" {
		return errors.New("wrong reminder machine")
	}
	switch method {
	case proto.MethodSessionEchoStatus:
		h.checks++
		in := params.(proto.SessionEchoParams)
		if in.SessionID != "s1" || in.ClientMsgID == "" {
			return errors.New("missing reminder echo target")
		}
		if len(h.keys) == 0 || string(in.ClientMsgID) != h.keys[len(h.keys)-1] {
			if h.echo == proto.EchoSeen {
				return errors.New("cannot confirm an unwritten reminder")
			}
			p, _ := h.load()
			if n := currentNudge(p); n == nil || !n.Dispatching || n.LastKey != string(in.ClientMsgID) {
				if len(p.RecoveryOps) == 0 || !p.RecoveryOps[0].NudgeDispatching || p.RecoveryOps[0].EffectKey != string(in.ClientMsgID) {
					return errors.New("probe before a dispatch claim")
				}
			}
		}
		*out.(*proto.SessionEchoStatus) = proto.SessionEchoStatus{State: h.echo}
		return nil
	case assistantwire.DeviceSessionSendOnce, proto.MethodSessionSendUnseen:
		data := params.(map[string]any)
		key := data["client_msg_id"].(string)
		h.methods = append(h.methods, method)
		h.keys = append(h.keys, key)
		if data["session_id"] != "s1" || key == "" {
			return errors.New("wrong reminder target")
		}
		p, _ := h.load()
		if n := currentNudge(p); n == nil || n.LastKey != key || !n.Dispatching || n.Delivery != proto.SessionDeliveryPrepared {
			if len(p.RecoveryOps) == 0 || p.RecoveryOps[0].EffectKey != key || !p.RecoveryOps[0].NudgeDispatching || p.RecoveryOps[0].NudgeDelivery != proto.SessionDeliveryPrepared {
				return errors.New("reminder sent before winning its dispatch claim")
			}
		}
		if h.writeErr != nil {
			return h.writeErr
		}
		if h.reply.Delivered != "none" {
			h.writes++
		}
		out.(*reminderReceipt).SessionSendReceipt = h.reply
		return nil
	}
	return errors.New("unexpected reminder RPC")
}

func (h *reminderNode) restart(t *testing.T) {
	t.Helper()
	p, _ := h.load()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var snapshot assistantwire.RolePipeline
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatal(err)
	}
	h.testCASStore = &testCASStore{doc: snapshot, rev: snapshot.Revision}
}

func (h *reminderNode) poll(t *testing.T, now time.Time) *assistantwire.RolePipeline {
	t.Helper()
	ctx := t.Context()
	p, _ := h.load()
	PollPending(ctx, Outstanding(map[string]*assistantwire.RolePipeline{"t1": p}), now,
		func(string) (TaskFacts, bool) { return h.TaskFactsFor(ctx), true },
		func(ctx context.Context, _ string, doc *assistantwire.RolePipeline, at time.Time) error {
			return ReconcileDelivery(ctx, h, doc, at)
		}, func(context.Context, string, time.Time) error { return nil }, t.Errorf)
	cur, _ := h.load()
	return cur
}

func manualNode(t *testing.T, now time.Time) (*assistantwire.RolePipeline, *reminderNode, *routeHostAdapter) {
	t.Helper()
	p, dev, h := manualNudgeFixture(t, now)
	node := &reminderNode{selfHealHost: dev, reply: proto.SessionSendReceipt{OK: true}}
	h.NudgeReceiptFn = func(ctx context.Context, id string, op assistantwire.RolePipelineRecoveryOp, at time.Time) error {
		return NudgeReceiptFor(ctx, id, op, "en", at, node, h.LoadFn)
	}
	return p, node, h
}

func TestManualNudgeExplicitNotSentRetriesOriginalKeyWithoutEcho(t *testing.T) {
	for _, failure := range []error{rpc.ErrNotSent, rpc.ErrNotWritten, assistantwire.ErrNoDevice} {
		t.Run(failure.Error(), func(t *testing.T) {
			now := time.Now().UTC()
			p, node, h := manualNode(t, now)
			node.writeErr = failure
			if _, _, err := Recover(t.Context(), h, "t1", manualNudgeRequest(), now); !errors.Is(err, failure) {
				t.Fatalf("failed write returned %v", err)
			}
			node.restart(t)
			cur, _ := node.load()
			op := cur.RecoveryOps[0]
			if op.NudgeSubmitted || op.NudgeDelivery != proto.SessionDeliveryNotSent || !op.Pending || op.Stale ||
				!op.NudgeRetryAt.Equal(now.Add(ReceiptNudgeDelay)) || op.NudgeAttempts != 0 || op.NudgeChecks != 1 || op.NudgeDispatching || !reflect.DeepEqual(cur.ReceiptNudge, p.ReceiptNudge) {
				t.Fatalf("unsent reminder did not preserve escalation and backoff: %+v", cur)
			}
			node.writeErr = nil
			if err := ReconcileRecovery(t.Context(), h, "t1", op.NudgeRetryAt.Add(-time.Nanosecond)); err != nil || len(node.keys) != 1 {
				t.Fatalf("early retry: %v", err)
			}
			if err := ReconcileRecovery(t.Context(), h, "t1", op.NudgeRetryAt); err != nil {
				t.Fatal(err)
			}
			cur, replayed, err := Recover(t.Context(), h, "t1", manualNudgeRequest(), op.NudgeRetryAt.Add(time.Second))
			if err != nil || !replayed || HasPendingRecovery(cur) || node.writes != 1 || node.checks != 0 ||
				!slices.Equal(node.keys, []string{op.EffectKey, op.EffectKey}) || !slices.Equal(node.methods, []string{assistantwire.DeviceSessionSendOnce, assistantwire.DeviceSessionSendOnce}) ||
				cur.ReceiptNudge.SentAt.IsZero() || cur.ReceiptNudge.Attempts != 1 || cur.RecoveryOps[0].NudgeAttempts != 1 || cur.RecoveryOps[0].NudgeDelivery != proto.SessionDeliveryDelivered {
				t.Fatalf("replay after explicit failure: writes=%d probes=%d keys=%v methods=%v err=%v", node.writes, node.checks, node.keys, node.methods, err)
			}
		})
	}
}

func TestManualNudgeRechecksHoldAfterSubmissionSave(t *testing.T) {
	now := time.Now().UTC()
	p, node, host := manualNode(t, now)
	node.afterSubmit = func() { node.facts.Waiting = true }
	if _, _, err := Recover(t.Context(), host, "t1", manualNudgeRequest(), now); err == nil {
		t.Fatal("a hold landed before the send")
	}
	cur, _ := node.load()
	op := cur.RecoveryOps[0]
	if node.afterSubmit != nil || len(node.keys) != 0 || node.writes != 0 || node.checks != 0 || op.NudgeAttempts != 0 || !op.Stale ||
		op.NudgeDelivery != proto.SessionDeliveryNotSent || op.NudgeSubmitted || cur.State != p.State || !reflect.DeepEqual(cur.ReceiptNudge, p.ReceiptNudge) {
		t.Fatalf("blocked reminder spent its real send budget or changed the escalation: %+v, keys=%v", op, node.keys)
	}
}

func TestManualNudgeRefusalAndExhaustionReleaseOwnership(t *testing.T) {
	for _, kind := range []string{"not sent", "rejected", "error refusal"} {
		t.Run(kind, func(t *testing.T) {
			now := time.Now().UTC()
			p, node, h := manualNode(t, now)
			want := 1
			switch kind {
			case "not sent":
				node.writeErr = rpc.ErrNotSent
				want = receiptNudgeAttemptsMax
			case "rejected":
				node.reply = proto.SessionSendReceipt{Delivered: "none"}
			default:
				node.writeErr = &rpc.Error{Code: "refused", Data: json.RawMessage(`{"delivered":"none"}`)}
			}
			if _, _, err := Recover(t.Context(), h, "t1", manualNudgeRequest(), now); err == nil {
				t.Fatal("failed reminder reported success")
			}
			for i := 1; i < want; i++ {
				node.restart(t)
				cur, _ := node.load()
				op := cur.RecoveryOps[0]
				if !op.Pending || op.NudgeSubmitted || op.NudgeDispatching || op.NudgeAttempts != 0 || op.NudgeChecks != i || op.NudgeRetryAt.Sub(now) != ReceiptNudgeDelay*time.Duration(i) {
					t.Fatalf("lost retry budget: %+v", op)
				}
				now = op.NudgeRetryAt
				if err := ReconcileRecovery(t.Context(), h, "t1", now); !errors.Is(err, rpc.ErrNotSent) {
					t.Fatalf("retry: %v", err)
				}
			}
			cur, _ := node.load()
			op := cur.RecoveryOps[0]
			if kind == "not sent" && (op.NudgeAttempts != 0 || op.NudgeChecks != receiptNudgeAttemptsMax || op.NudgeDispatching) {
				t.Fatalf("unwritten attempts charged a send: %+v", op)
			}
			if HasPendingRecovery(cur) || pendingManualNudge(cur) || !op.Stale || op.NudgeSubmitted || !op.NudgeRetryAt.IsZero() || node.checks != 0 || node.writes != 0 || len(node.keys) != want ||
				!reflect.DeepEqual(cur.ReceiptNudge, p.ReceiptNudge) || cur.State != p.State {
				t.Fatalf("failed operation retained ownership or consumed a reminder: %+v", op)
			}
			if _, _, err := Recover(t.Context(), h, "t1", manualNudgeRequest(), now.Add(time.Hour)); err == nil || len(node.keys) != want {
				t.Fatalf("stale replay revived the rejected send: %v", err)
			}
		})
	}
}

func TestReceiptNudgeQueuedUntilExactEchoAcrossRestart(t *testing.T) {
	for _, kind := range []string{"queued", "held", "compact", "waiting"} {
		t.Run(kind, func(t *testing.T) {
			now := time.Now().UTC()
			p := stoppedStagePipeline(t, now)
			node := &reminderNode{selfHealHost: &selfHealHost{testCASStore: newTestCASStore(p), known: true, sessions: idleSession()}}
			node.reply = proto.SessionSendReceipt{OK: true, Queued: kind == "queued", Held: kind == "held", Compact: kind == "compact", Waits: kind == "waiting"}
			queued := node.poll(t, now)
			n := queued.ReceiptNudge
			if n == nil || n.Delivery != proto.SessionDeliveryQueued || !n.SentAt.IsZero() || n.Count != 1 || n.Attempts != 1 || node.writes != 1 || n.LastKey != node.keys[0] {
				t.Fatalf("queue incorrectly settled: writes=%d nudge=%+v", node.writes, n)
			}
			if manualNudgeAllowed(queued, TaskFacts{ReceiptMissing: true}) {
				t.Fatal("manual reminder can replace an acknowledged queue entry")
			}
			node.restart(t)
			node.poll(t, n.NextAt.Add(-time.Nanosecond))
			if node.checks != 0 {
				t.Fatal("probe bypassed backoff")
			}
			for i := range receiptNudgeAttemptsMax + 2 {
				node.echo = proto.EchoKnownUnseen
				if i%2 == 0 {
					node.echo = proto.EchoUnknown
				}
				if i > 1 {
					node.facts.Waiting = true
					node.sessions[0].State = proto.StateWorking
				}
				now = n.NextAt
				cur := node.poll(t, now)
				n = cur.ReceiptNudge
				if n.Delivery != proto.SessionDeliveryQueued || !n.SentAt.IsZero() || n.Escalated || n.Count != 1 || n.Attempts != 1 || n.LastKey != node.keys[0] ||
					len(node.keys) != 1 || node.writes != 1 || node.checks != i+1 || !n.NextAt.After(now) {
					t.Fatalf("queued reminder consumed an attempt or changed keys: %+v checks=%d sends=%d", n, node.checks, node.writes)
				}
			}
			node.restart(t)
			now = n.NextAt
			node.echo = proto.EchoSeen
			cur := node.poll(t, now)
			n = cur.ReceiptNudge
			if n.Delivery != proto.SessionDeliveryDelivered || !n.SentAt.Equal(now) || !n.NextAt.Equal(now.Add(ReceiptNudgeDelay)) || n.LastKey != node.keys[0] ||
				len(node.keys) != 1 || node.writes != 1 || node.checks != receiptNudgeAttemptsMax+3 {
				t.Fatalf("exact echo did not settle one reminder: %+v", n)
			}
			if err := SelfHealReceiptMissing(t.Context(), node, queued, now.Add(time.Hour)); err != nil || node.writes != 1 || node.checks != receiptNudgeAttemptsMax+3 {
				t.Fatalf("old timer re-used a settled key: %v", err)
			}
		})
	}
}

func TestManualNudgeQueuedKnownUnseenOnlyProbes(t *testing.T) {
	now := time.Now().UTC()
	p, node, h := manualNode(t, now)
	node.reply.Queued = true
	node.echo = proto.EchoKnownUnseen
	if _, _, err := Recover(t.Context(), h, "t1", manualNudgeRequest(), now); !errors.Is(err, ErrConflict) {
		t.Fatalf("queued reply: %v", err)
	}
	node.restart(t)
	queued, _ := node.load()
	if err := ReconcileRecovery(t.Context(), h, "t1", queued.RecoveryOps[0].NudgeRetryAt); !errors.Is(err, ErrConflict) {
		t.Fatalf("unseen queue reply: %v", err)
	}
	waiting, _ := node.load()
	op := waiting.RecoveryOps[0]
	if !op.Pending || op.NudgeDelivery != proto.SessionDeliveryQueued || op.NudgeAttempts != 1 || !reflect.DeepEqual(waiting.ReceiptNudge, p.ReceiptNudge) || len(node.keys) != 1 || node.checks != 1 {
		t.Fatalf("queue was retried or marked delivered: %+v", op)
	}
	node.echo = proto.EchoSeen
	h.TaskFactsFn = func(context.Context, string) TaskFacts { return TaskFacts{ReadFailed: true} }
	if err := ReconcileRecovery(t.Context(), h, "t1", op.NudgeRetryAt); err != nil {
		t.Fatal(err)
	}
	cur, _ := node.load()
	if node.writes != 1 || node.checks != 2 || len(node.keys) != 1 || HasPendingRecovery(cur) || cur.ReceiptNudge.SentAt.IsZero() || cur.ReceiptNudge.LastKey != op.EffectKey {
		t.Fatalf("confirmation depended on new send eligibility: %+v", cur)
	}
}

func TestReceiptNudgeUnknownRequiresGuardedRetryAfterRestart(t *testing.T) {
	now := time.Now().UTC()
	node := &reminderNode{
		selfHealHost: &selfHealHost{testCASStore: newTestCASStore(stoppedStagePipeline(t, now)), known: true, sessions: idleSession()},
		writeErr:     errors.New("lost connection"),
		reply:        proto.SessionSendReceipt{OK: true},
	}
	p := node.poll(t, now)
	first := p.ReceiptNudge
	if first.Delivery != proto.SessionDeliveryUnknown || !first.SentAt.IsZero() || len(node.keys) != 1 {
		t.Fatalf("lost reply: %+v", first)
	}
	node.restart(t)
	node.echo = proto.EchoKnownUnseen
	node.facts.Waiting = true
	p = node.poll(t, first.NextAt)
	if p.ReceiptNudge.Delivery != proto.SessionDeliveryNotSent || !p.ReceiptNudge.RetryUnseen || node.checks != 1 || len(node.keys) != 1 {
		t.Fatalf("expected probe only: %+v", p)
	}
	node.restart(t)
	node.poll(t, p.ReceiptNudge.NextAt)
	if len(node.keys) != 1 {
		t.Fatal("guarded retry ignored external wait")
	}
	node.facts.Waiting = false
	node.writeErr = rpc.ErrNotSent
	p = node.poll(t, p.ReceiptNudge.NextAt)
	if p.ReceiptNudge.Delivery != proto.SessionDeliveryNotSent || !p.ReceiptNudge.RetryUnseen || p.ReceiptNudge.Attempts != 1 ||
		p.ReceiptNudge.Count != 1 || p.ReceiptNudge.DeferredChecks != 1 || p.ReceiptNudge.Dispatching {
		t.Fatalf("retry lost its guard: %+v", p.ReceiptNudge)
	}
	node.restart(t)
	node.writeErr = nil
	p = node.poll(t, p.ReceiptNudge.NextAt)
	if p.ReceiptNudge.Delivery != proto.SessionDeliveryDelivered || p.ReceiptNudge.SentAt.IsZero() || node.writes != 1 ||
		p.ReceiptNudge.Count != 1 || p.ReceiptNudge.Attempts != 2 ||
		!slices.Equal(node.keys, []string{first.LastKey, first.LastKey, first.LastKey}) ||
		!slices.Equal(node.methods, []string{assistantwire.DeviceSessionSendOnce, proto.MethodSessionSendUnseen, proto.MethodSessionSendUnseen}) {
		t.Fatalf("unconfirmed retry: %+v calls=%v keys=%v", p.ReceiptNudge, node.methods, node.keys)
	}
}

// The initial observation always sees an idle worker. The second read runs
// after the reservation CAS and can discover a different live condition.
type lateReminderGate struct {
	*reminderNode
	mode  string
	reads int
}

func (h *lateReminderGate) StageSessions(context.Context, *assistantwire.RolePipeline) ([]proto.Session, bool) {
	h.reads++
	ss := idleSession()
	if h.reads%2 == 0 {
		switch h.mode {
		case "working":
			ss[0].State = proto.StateWorking
		case "interaction":
			ss[0].PendingInteractions = 1
		case "waiting":
			h.facts.Waiting = true
		case "unavailable":
			return nil, false
		}
	}
	return ss, true
}

func TestReceiptNudgeLateGatesPreserveBudgetUntilPhysicalSend(t *testing.T) {
	for _, initial := range []string{"first reminder", "second reminder", "guarded retry"} {
		t.Run(initial, func(t *testing.T) {
			now := time.Now().UTC().Add(time.Hour)
			p := stoppedStagePipeline(t, now)
			spent, attempts := 0, 0
			if initial != "first reminder" {
				spent = 1
				p.ReceiptNudge = &assistantwire.RolePipelineReceiptNudge{StageIndex: 0, Round: 1, MachineID: "box", SessionID: "s1", Count: spent, Max: ReceiptNudgeMax,
					LastKey: "prior", SentAt: now.Add(-2 * ReceiptNudgeDelay), LastAt: now.Add(-2 * ReceiptNudgeDelay), NextAt: now.Add(-ReceiptNudgeDelay), Delivery: proto.SessionDeliveryDelivered, Attempts: 1}
				if initial == "guarded retry" {
					attempts = receiptNudgeAttemptsMax - 1
					n := p.ReceiptNudge
					n.Attempts, n.SentAt, n.Delivery, n.RetryUnseen = attempts, time.Time{}, proto.SessionDeliveryNotSent, true
				}
			}
			h := &lateReminderGate{reminderNode: &reminderNode{
				selfHealHost: &selfHealHost{testCASStore: newTestCASStore(p)},
				reply:        proto.SessionSendReceipt{OK: true},
			}}
			var firstKey string
			for i, mode := range []string{"working", "unavailable", "interaction", "waiting", "working", "unavailable"} {
				h.mode, h.facts = mode, TaskFacts{}
				before, _ := h.load()
				if err := SelfHealReceiptMissing(t.Context(), h, before, now); err != nil {
					t.Fatal(err)
				}
				h.restart(t)
				current, _ := h.load()
				n := current.ReceiptNudge
				if n == nil || n.Count != spent || n.Attempts != attempts || n.Delivery != proto.SessionDeliveryPrepared || !n.SentAt.IsZero() || n.Escalated ||
					n.LastKey == "" || len(h.keys) != 0 || h.writes != 0 || h.checks != 0 || current.State != assistantwire.RolePipelineRunning {
					t.Fatalf("check %d (%s) consumed the RPC budget: reads=%d calls=%v nudge=%+v", i, mode, h.reads, h.keys, n)
				}
				if firstKey == "" {
					firstKey = n.LastKey
				}
				next, ok := nextReceiptNudgeAt(current, now)
				if !ok || n.LastKey != firstKey || n.DeferredChecks != min(i+1, receiptNudgeCheckBackoffMax) || next.Sub(now) != ReceiptNudgeDelay*time.Duration(n.DeferredChecks) {
					t.Fatalf("check %d lost the reservation or observation backoff: %+v", i, n)
				}
				h.facts = TaskFacts{}
				if err := SelfHealReceiptMissing(t.Context(), h, current, next.Add(-time.Nanosecond)); err != nil {
					t.Fatal(err)
				}
				early, _ := h.load()
				if early.Revision != current.Revision || len(h.keys) != 0 || h.reads != 2*(i+1) {
					t.Fatal("early observation bypassed backoff")
				}
				now = next
			}
			h.mode = ""
			ready, _ := h.load()
			if err := SelfHealReceiptMissing(t.Context(), h, ready, now); err != nil {
				t.Fatal(err)
			}
			live, _ := h.load()
			n := live.ReceiptNudge
			wantCount, method := spent+1, assistantwire.DeviceSessionSendOnce
			if initial == "guarded retry" {
				wantCount, method = spent, proto.MethodSessionSendUnseen
			}
			if n.Count != wantCount || n.Attempts != attempts+1 || n.DeferredChecks != 0 || n.Delivery != proto.SessionDeliveryDelivered || !n.SentAt.Equal(now) ||
				n.Escalated || n.LastKey != firstKey || h.writes != 1 || !slices.Equal(h.keys, []string{firstKey}) || !slices.Equal(h.methods, []string{method}) {
				t.Fatalf("after gates cleared: sends=%v methods=%v reminder=%+v", h.keys, h.methods, n)
			}
		})
	}
}

// Live reads can disable roles or discover a hold after the prepared key
// is durable. Match the real store's disabled read behavior and inject a
// failure in the subsequent attempt to save a longer observation backoff.
type interruptedReminderHost struct {
	*reminderNode
	disable, failBackoff bool
	submissions, failed  int
}

func (h *interruptedReminderHost) StageSessions(ctx context.Context, p *assistantwire.RolePipeline) ([]proto.Session, bool) {
	sessions, known := h.reminderNode.StageSessions(ctx, p)
	if h.stageSessions == 2 {
		if h.disable {
			h.off = true
		} else {
			sessions[0].State = proto.StateWorking
		}
	}
	return sessions, known
}

func (h *interruptedReminderHost) Load(ctx context.Context) (*assistantwire.RolePipeline, error) {
	if !h.On(ctx) {
		return nil, nil
	}
	return h.reminderNode.Load(ctx)
}

func (h *interruptedReminderHost) Save(ctx context.Context, p *assistantwire.RolePipeline, revision int64, now time.Time) (*assistantwire.RolePipeline, error) {
	n := p.ReceiptNudge
	if n.Delivery == proto.SessionDeliverySubmitted {
		h.submissions++
	}
	if h.failBackoff && n.DeferredChecks != 0 {
		h.failed++
		return nil, errors.New("observation backoff write failed")
	}
	return h.reminderNode.Save(ctx, p, revision, now)
}

func TestReceiptNudgeRolesDisabledAfterReservation(t *testing.T) {
	checkInterruptedReminder(t, true)
}

func TestReceiptNudgeBackoffWriteFailureAcrossRestart(t *testing.T) {
	checkInterruptedReminder(t, false)
}

func checkInterruptedReminder(t *testing.T, disable bool) {
	t.Helper()
	for _, path := range []string{"automatic", "manual"} {
		t.Run(path, func(t *testing.T) {
			now := time.Now().UTC().Add(time.Hour)
			_, node, route := manualNode(t, now)
			p := stoppedStagePipeline(t, now)
			node.testCASStore = newTestCASStore(p)
			host := &interruptedReminderHost{reminderNode: node, disable: disable, failBackoff: !disable}
			if err := SelfHealReceiptMissing(t.Context(), host, p, now); err != nil {
				t.Fatal(err)
			}
			if host.stageSessions != 2 || host.submissions != 0 || host.off != disable || !disable && host.failed != 1 {
				t.Fatalf("preflight: reads=%d submissions=%d off=%v write failures=%d", host.stageSessions, host.submissions, host.off, host.failed)
			}
			node.restart(t)
			node.off = false
			cur, _ := node.load()
			n := cur.ReceiptNudge
			if n == nil || n.LastKey == "" || n.Delivery != proto.SessionDeliveryPrepared || n.Count != 0 || n.Attempts != 0 ||
				!n.LastAt.IsZero() || !n.SentAt.IsZero() || !n.NextAt.Equal(now.Add(ReceiptNudgeDelay)) || n.Escalated ||
				pendingAutomaticNudge(cur) || len(node.keys) != 0 || node.writes != 0 || node.checks != 0 {
				t.Fatalf("interrupted observation spent a send or blocked recovery: %+v calls=%v", n, node.keys)
			}
			wantChecks := 0
			if n.Dispatching {
				wantChecks = 1
			}
			wantKey := n.LastKey
			if path == "manual" {
				saved, replayed, err := Recover(t.Context(), route, "t1", manualNudgeRequest(), now.Add(time.Second))
				if err != nil || replayed || HasPendingRecovery(saved) || len(saved.RecoveryOps) != 1 {
					t.Fatalf("manual reminder unavailable: replayed=%v err=%v saved=%+v", replayed, err, saved)
				}
				wantKey = saved.RecoveryOps[0].EffectKey
			}
			// A manual send supersedes the reservation before its deadline.
			cur = node.poll(t, n.NextAt)
			got := cur.ReceiptNudge
			if got == nil || got.Count != 1 || got.Attempts != 1 || got.SentAt.IsZero() || got.Delivery != proto.SessionDeliveryDelivered ||
				got.LastKey != wantKey || node.checks != wantChecks || node.writes != 1 || !slices.Equal(node.keys, []string{wantKey}) {
				t.Fatalf("expected one real reminder after restart: %+v calls=%v probes=%d", got, node.keys, node.checks)
			}
		})
	}
}
