package deliverytest

import (
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Feishu connects the card, node, acceptance book, outbox and real digest.
type Feishu struct {
	Handback
	Lang      i18n.Lang
	Notes     func() []string
	Reply     func(string, string) bool
	Answered  func() bool
	Reconcile func() error
}

func CheckFeishuReplies(t *testing.T, open func(testing.TB) *db.DB, setup func(*testing.T, *db.DB) Feishu) {
	t.Helper()
	const choice = "Proceed with the smaller rollout"
	for _, tc := range []struct {
		name            string
		err             error
		delivered       string
		initial         proto.SessionEchoState
		afterRestart    proto.SessionEchoState
		queued, handoff bool
	}{
		{name: "node_seen", err: rpc.ErrClosed, initial: proto.EchoSeen},
		{name: "unknown_then_seen", err: errors.New("temporary network break"), initial: proto.EchoUnknown, afterRestart: proto.EchoSeen},
		{name: "unknown_then_unseen", err: errors.New("temporary network break"), initial: proto.EchoUnknown, afterRestart: proto.EchoKnownUnseen, handoff: true},
		{name: "queued_then_seen", queued: true, initial: proto.EchoKnownUnseen, afterRestart: proto.EchoSeen},
		{name: "not_sent", err: rpc.NotSent(errors.New("a dialog is open")), handoff: true},
		{name: "rejected", err: &rpc.Error{Code: "input_draft", Message: "a dialog is open"}, handoff: true},
		{name: "negative_receipt", delivered: "none", handoff: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PERSONA_RELAY_ROW_WRITES", "0")
			database := open(t)
			h := setup(t, database)
			var sends, probes atomic.Int32
			var key, wireText, echo atomic.Value
			echo.Store(tc.initial)
			for _, method := range []string{assistantwire.DeviceSessionSend, proto.MethodSessionSendUnseen} {
				h.OnNode(method, func(machine string, raw json.RawMessage) (any, error) {
					var p struct {
						Session string `json:"session_id"`
						ID      string `json:"client_msg_id"`
						Text    string `json:"text"`
					}
					attempt := sends.Add(1)
					if err := json.Unmarshal(raw, &p); err != nil || machine != h.Machine || p.Session != h.Session || !strings.Contains(p.Text, choice) ||
						p.ID == "" || attempt != 1 {
						t.Errorf("unexpected decision send: %s %s (%v)", machine, raw, err)
					}
					key.Store(p.ID)
					wireText.Store(p.Text)
					if tc.err != nil {
						return nil, tc.err
					}
					return proto.SessionSendReceipt{OK: true, Queued: tc.queued, Delivered: tc.delivered}, nil
				})
			}
			h.OnNode(proto.MethodSessionEchoStatus, func(machine string, raw json.RawMessage) (any, error) {
				var p proto.SessionEchoParams
				if err := json.Unmarshal(raw, &p); err != nil || machine != h.Machine || string(p.SessionID) != h.Session || string(p.ClientMsgID) != key.Load() {
					t.Errorf("echo did not use original target and key: %s %s (%v)", machine, raw, err)
				}
				probes.Add(1)
				return proto.SessionEchoStatus{State: echo.Load().(proto.SessionEchoState)}, nil
			})
			if !h.Reply("om_words", choice) || !h.Answered() {
				t.Fatal("owner's decision was not recorded")
			}
			signalKey := "undelivered|" + h.AskedAt.UTC().Format(time.RFC3339Nano)
			pending := func() signal { return readPending(t, database)[h.Task+"|idle@"+signalKey] }
			check := func(delivery string) {
				t.Helper()
				r := h.Receipt()
				if r == nil || r.Delivery != delivery || r.SourceMessage != "feishu-om_words" || r.Choice != choice || r.ProbeID == "" || r.ProbeID != key.Load() ||
					r.ProbeMachine != h.Machine || r.ProbeSession != h.Session || !r.DecisionAskedAt.Equal(h.AskedAt) || sends.Load() != 1 {
					t.Fatalf("wanted %s for the original reply, got %+v (sends=%d)", delivery, r, sends.Load())
				}
				// The transport adds source metadata after the key is derived.
				if r.RelayText == "" || !strings.HasSuffix(wireText.Load().(string), r.RelayText) ||
					r.ProbeID != taskapp.DecisionSendClientMsgID(h.Task, h.AskedAt, h.Session, r.RelayText) {
					t.Fatal("the recorded reply and key do not match the original send")
				}
				if delivery == "pending" && (!r.ProbePhase.AwaitingReceipt() || !r.NeedsReconcile || r.HandbackPending() || !r.Sweepable() || r.PipelineResumePending) {
					t.Fatalf("pending reply became final: %+v", r)
				}
				if delivery != "none" && pending().Handoff {
					t.Fatal("sent or unconfirmed answer entered the supervisor outbox")
				}
			}
			reconcile := func() {
				t.Helper()
				if err := h.Reconcile(); err != nil {
					t.Fatal(err)
				}
			}
			if tc.afterRestart != "" {
				check("pending")
				says := "assistant-reports.decision_chosen_pending_delivery"
				if tc.queued {
					says = "assistant-reports.decision_chosen_queued"
				}
				want := i18n.T(h.Lang, says, i18n.Args{"option": choice})
				if n := h.Notes(); len(n) == 0 || n[len(n)-1] != want {
					t.Fatalf("pending note %q", n)
				}
				h.Wake()
				h.Restart()
				before := probes.Load()
				reconcile()
				check("pending")
				if probes.Load() <= before {
					t.Fatal("recovery did not query the original key")
				}
				echo.Store(tc.afterRestart)
				reconcile()
			}
			if tc.handoff {
				check("none")
				g := pending()
				if !g.Handoff || g.Key != signalKey || !strings.Contains(g.Detail, choice) {
					t.Fatalf("missing original handoff: %+v", g)
				}
				if tc.name == "not_sent" {
					want := i18n.T(h.Lang, "assistant-reports.accept_decided_not_sent", i18n.Args{"error": "a dialog is open"})
					if n := h.Notes(); len(n) == 0 || n[len(n)-1] != want || !strings.Contains(g.Detail, "a dialog is open") {
						t.Fatalf("reply note %q, supervisor: %+v", n, g)
					}
				}
			} else {
				check("sent")
				if probes.Load() == 0 {
					t.Fatal("no receipt proof")
				}
			}
			h.Reply("om_again", choice)
			for range 2 {
				h.Restart()
				reconcile()
				h.Wake()
			}
			count := 0
			for _, send := range h.Sent() {
				if text, _ := send["text"].(string); strings.Contains(text, "signal=idle") {
					count += strings.Count(text, choice)
				}
			}
			if sends.Load() != 1 || count > 1 || (count == 1) != tc.handoff {
				t.Fatalf("sends=%d handbacks=%d", sends.Load(), count)
			}
			CheckDecisionRows(t, database, h.Task, "todo:decision@"+h.AskedAt.UTC().Format(time.RFC3339Nano))
		})
	}
}
