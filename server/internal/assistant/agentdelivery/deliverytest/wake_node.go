package deliverytest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/startreceipt"
	"github.com/nwverse/persona/server/internal/proto"
)

type WakeCounts struct {
	Calls, Wakes, Sends, Echoes atomic.Int32
	Seen                        atomic.Bool
}

// InstallWakeNode drives a real node receipt store and checks the exact answer and wake addresses.
func InstallWakeNode(t *testing.T, machine string, live proto.Session, compact bool, fault string, savedWakeKey func() string,
	onWake func(func(string, json.RawMessage) (any, error)),
	onNode func(string, func(string, json.RawMessage) (any, error)), becomeLive func(proto.Session)) *WakeCounts {
	t.Helper()
	entity := agentdelivery.DecisionEntity(live)
	counts := new(WakeCounts)
	nodeDir := t.TempDir()
	var original atomic.Pointer[string]
	var wakeKey atomic.Pointer[string]
	onWake(func(computer string, raw json.RawMessage) (any, error) {
		var in map[string]any
		if json.Unmarshal(raw, &in) != nil || computer != machine || in["resume_session_id"] != entity || in["resume_key"] == nil || in["prompt"] != nil || in["client_msg_id"] != nil || in["idempotency_key"] != nil {
			t.Errorf("wake must only resume the original session: %s %s", computer, raw)
		}
		key, _ := in["resume_key"].(string)
		wakeKey.CompareAndSwap(nil, &key)
		if key == "" || *wakeKey.Load() != key || fault == "before-rpc" && savedWakeKey() != key {
			t.Errorf("wake reused a different key: %q, first %q, stored %q", key, *wakeKey.Load(), savedWakeKey())
		}
		attempt := counts.Calls.Add(1)
		out, err := (&startreceipt.Store{}).Resume(t.Context(), nodeDir, raw, func(json.RawMessage) (any, error) {
			counts.Wakes.Add(1)
			return map[string]any{"session": live}, nil
		})
		if err == nil && fault == "lost-reply" && attempt == 1 {
			return nil, context.DeadlineExceeded // keep the list stale and require exact node receipt replay
		}
		if err == nil {
			becomeLive(live)
		}
		return out, err
	})
	onNode(assistantwire.DeviceSessionSend, func(computer string, raw json.RawMessage) (any, error) {
		var in struct {
			proto.SessionEchoParams
			Compact bool `json:"compact_if_full"`
		}
		if json.Unmarshal(raw, &in) != nil || computer != machine || string(in.SessionID) != entity || in.ClientMsgID == "" || counts.Wakes.Load() != 1 || in.Compact != compact {
			t.Errorf("answer must follow the original wake under its own key: %s %s", computer, raw)
		}
		key := string(in.ClientMsgID)
		original.CompareAndSwap(nil, &key)
		counts.Sends.Add(1)
		return proto.SessionSendReceipt{OK: true, Queued: true, Compacted: in.Compact}, nil
	})
	onNode(proto.MethodSessionSendUnseen, func(string, json.RawMessage) (any, error) {
		t.Error("a device-owned answer was resent")
		counts.Sends.Add(1)
		return nil, errors.New("unexpected guarded send")
	})
	onNode(proto.MethodSessionEchoStatus, func(computer string, raw json.RawMessage) (any, error) {
		var in proto.SessionEchoParams
		if key := original.Load(); json.Unmarshal(raw, &in) != nil || key == nil || string(in.ClientMsgID) != *key || computer != machine || string(in.SessionID) != entity {
			t.Errorf("echo must use the exact original answer key: %s %s", computer, raw)
		}
		counts.Echoes.Add(1)
		if counts.Seen.Load() {
			return proto.SessionEchoStatus{State: proto.EchoSeen}, nil
		}
		return proto.SessionEchoStatus{State: proto.EchoUnknown}, nil
	})
	return counts
}

func StoppedWakeSession(row proto.Session, mode string, alias bool) proto.Session {
	switch mode {
	case "compacted":
		row.ContextWindow, row.ContextTokens = 200000, 190000
	case "with-goal":
		row.Agent = "codex"
		row.Goal = &proto.GoalInfo{Objective: "Complete the rollout", Status: proto.GoalActive}
	}
	if alias {
		row.SetAliases([]string{row.SessionID})
		row.SessionID = "188d8b74-0e65-4660-8392-be7c5d414db4"
	}
	return row
}

type StoppedWakeFixture struct {
	Answer  func() (int, string)
	State   func() assistantwire.RolePipelineState
	Receipt func() *agentdelivery.DecisionAnswerReceipt
	Restart func()
	List    func(...proto.Session)
	Cut     func() bool
}

func CheckStoppedWakeRestart(t *testing.T, mode, fault string, alias bool, live proto.Session, wire *WakeCounts, h StoppedWakeFixture) {
	t.Helper()
	wakes, wakeCalls, sends, echoes := &wire.Wakes, &wire.Calls, &wire.Sends, &wire.Echoes
	wantCut := fault == "before-rpc" || fault == "wake" || fault == "queue"
	wantUnsent := fault == "before-rpc" || fault == "lost-reply" || fault == "wake"
	if code, body := h.Answer(); code != http.StatusAccepted || (wakes.Load() == 0) != (fault == "before-rpc") || wakes.Load() > 1 || h.Cut() != wantCut || (sends.Load() == 0) != wantUnsent {
		t.Fatalf("%s first attempt: HTTP %d %s, wakes=%d sends=%d cut=%v", mode, code, body, wakes.Load(), sends.Load(), h.Cut())
	}
	h.Restart()
	if alias {
		other := live
		other.SessionID = "a2b3ecc0-39e7-4b55-99f4-63505a7b4cd5"
		for _, rows := range [][]proto.Session{{live, other}, {other}} {
			h.List(rows...)
			if code, body := h.Answer(); code != http.StatusAccepted || sends.Load() != 0 || wakeCalls.Load() != 1 || h.State() != assistantwire.RolePipelineNeedsUser {
				t.Fatalf("ambiguous or rebound alias caused an effect: HTTP %d %s, wakes=%d sends=%d", code, body, wakeCalls.Load(), sends.Load())
			}
		}
		h.List(live)
	}
	for range 2 {
		if code, body := h.Answer(); code != http.StatusAccepted || wakes.Load() != 1 || sends.Load() != 1 || h.State() != assistantwire.RolePipelineNeedsUser {
			t.Fatalf("pending replay: HTTP %d %s, wakes=%d sends=%d", code, body, wakes.Load(), sends.Load())
		}
	}
	wire.Seen.Store(true)
	for range 2 {
		if code, body := h.Answer(); code != http.StatusOK {
			t.Fatalf("confirmed replay: HTTP %d %s", code, body)
		}
	}
	wantCalls := int32(1)
	if fault == "lost-reply" {
		wantCalls = 2
	}
	if r := h.Receipt(); r == nil || r.Delivery != "sent" || r.PipelineResumePending || wakes.Load() != 1 || wakeCalls.Load() != wantCalls || sends.Load() != 1 || echoes.Load() < 2 || h.State() != assistantwire.RolePipelineRunning {
		t.Fatalf("confirmation did not settle one delivery: %+v, wakes=%d sends=%d echoes=%d", r, wakes.Load(), sends.Load(), echoes.Load())
	}
}

// WakeFault interrupts a durable wake or answer at the selected write boundary.
type WakeFault struct {
	Mode                    string
	Cut                     atomic.Bool
	FailAfterRelink         atomic.Bool
	FailAfterRelinkOrdinary atomic.Bool
	FailRelease             atomic.Bool
	OnSubmitted             func(*agentdelivery.DecisionAnswerReceipt)
	Key                     proto.ResumeIdempotencyKey
}

// ReleaseWithFault wraps ReleaseTodoAgent with WakeFault.FailRelease.
func ReleaseWithFault(fault *WakeFault, release func() error) error {
	if fault.FailRelease.Load() {
		return errors.New("transient postgres release failure")
	}
	return release()
}

func PutWakeSettings[A any](fault *WakeFault, asks map[string]*A, answer func(*A) *agentdelivery.DecisionAnswerReceipt, persist func() error) error {
	for _, ask := range asks {
		if ask == nil || answer(ask) == nil {
			continue
		}
		r := answer(ask)
		if fault.FailAfterRelink.Load() && !r.TemporaryLinkedAt.IsZero() && !r.BindingPending && fault.Cut.CompareAndSwap(false, true) {
			return agentdelivery.ErrDecisionResumePending
		}
		if fault.FailAfterRelinkOrdinary.Load() && !r.TemporaryLinkedAt.IsZero() && !r.BindingPending && fault.Cut.CompareAndSwap(false, true) {
			return errors.New("transient postgres write failure after relink")
		}
		if fault.Mode == "before-rpc" && r.Resume.Key != "" && r.Resume.Submitted && !r.Resume.Ready && fault.Cut.CompareAndSwap(false, true) {
			fault.Key = r.Resume.Key
			if err := persist(); err != nil {
				return err
			}
			return errors.New("interrupted after persisting the wake and before sending it")
		}
		if r.Resume.Ready && (fault.Mode == "wake" || fault.Mode == "queue" && r.ProbePhase == proto.SessionDeliveryQueued) &&
			fault.Cut.CompareAndSwap(false, true) {
			return errors.New("interrupted before saving the resume or queue receipt")
		}
		if fault.OnSubmitted != nil && r.ProbePhase == proto.SessionDeliverySubmitted && fault.Cut.CompareAndSwap(false, true) {
			if err := persist(); err != nil {
				return err
			}
			fault.OnSubmitted(r)
			return nil
		}
	}
	return persist()
}
