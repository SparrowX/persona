package deliverytest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// DecisionUnseen models authoritative evidence that permits one guarded retry.
func DecisionUnseen(string, json.RawMessage) (any, error) {
	return proto.SessionEchoStatus{State: proto.EchoKnownUnseen}, nil
}

type UnknownAnswer struct {
	Key      string
	Fail     func(error)
	Accept   func() *httptest.ResponseRecorder
	Recorded func()
	Receipt  func() *agentdelivery.DecisionAnswerReceipt
	Waiting  func() bool
	Sends    func() int
	Retry    func()
	Told     func() []assistantwire.TodoAnswerDelivery
}

// CheckUnknownAnswer follows an unconfirmed write through a repeated click,
// authoritative negative evidence, guarded retry and hub acknowledgment.
func CheckUnknownAnswer(t *testing.T, wait func(testing.TB, string, func() bool), h UnknownAnswer) {
	t.Helper()
	h.Fail(context.DeadlineExceeded)
	rec := h.Accept()
	var reply map[string]any
	if rec.Code != http.StatusAccepted || json.Unmarshal(rec.Body.Bytes(), &reply) != nil || reply["delivered"] != "pending" {
		t.Fatalf("pending reply: %d %s", rec.Code, rec.Body)
	}
	h.Recorded()
	if got := h.Receipt(); got == nil || got.Delivery != "pending" || !h.Waiting() {
		t.Fatalf("unconfirmed reply allowed continuation: %+v", got)
	}
	before := h.Sends()
	if again := h.Accept(); again.Code != http.StatusAccepted {
		t.Fatalf("repeat accept: %d %s", again.Code, again.Body)
	}
	h.Recorded()
	if sends := h.Sends(); sends != before {
		t.Fatalf("repeat caused a send: %d -> %d", before, sends)
	}
	h.Fail(nil)
	h.Retry()
	wait(t, "recorded decision delivery", func() bool { r := h.Receipt(); return r != nil && r.Delivery == "sent" })
	wait(t, "the hub told how the answer went", func() bool { return len(h.Told()) > 0 })
	want := assistantwire.TodoAnswerDelivery{Ref: h.Key, Delivered: "yes"}
	for _, told := range h.Told() {
		if told != want {
			t.Fatalf("told the hub %+v, want %+v", told, want)
		}
	}
	if sends := h.Sends(); sends != before+1 {
		t.Fatalf("retry sends: %d -> %d", before, sends)
	}
	if third := h.Accept(); third.Code != http.StatusOK {
		t.Fatalf("sent replay: %d %s", third.Code, third.Body)
	}
	h.Recorded()
}

type failedFinalReceipt struct {
	database *db.DB
	failed   atomic.Bool
}

// Keep the acknowledged transport record but fail the save that ends the card.
func (st *failedFinalReceipt) PutAcceptanceSettings(ctx context.Context, asks, outside any) error {
	raw, err := json.Marshal(asks)
	if err != nil {
		return err
	}
	var saved map[string]struct {
		Answer *agentdelivery.DecisionAnswerReceipt `json:"answer_receipt"`
	}
	if err := json.Unmarshal(raw, &saved); err != nil {
		return err
	}
	for _, a := range saved {
		if a.Answer != nil && a.Answer.Delivery == "sent" && st.failed.CompareAndSwap(false, true) {
			return errors.New("interrupted before saving the final card")
		}
	}
	return st.database.PutAcceptanceSettings(ctx, asks, outside)
}

type Settlement struct {
	Task, Machine, Session  string
	Asked                   time.Time
	Accept                  func() *httptest.ResponseRecorder
	List                    func(...proto.Session)
	OnNode                  func(string, NodeReply)
	Restart, Settle, Resume func()
	Blocked                 func() bool
}

func CheckLocalSettlement(t *testing.T, open func(testing.TB) *db.DB, setup func(*testing.T, *db.DB, platform.Store) Settlement) {
	t.Helper()
	for _, state := range []string{"offline", "rebound"} {
		t.Run(state, func(t *testing.T) {
			database := open(t)
			st := &failedFinalReceipt{database: database}
			h := setup(t, database, platformtest.OverrideDB(database, st))
			read := func() agentdelivery.DecisionAnswerReceipt {
				t.Helper()
				var saved map[string]struct {
					Answer *agentdelivery.DecisionAnswerReceipt `json:"answer_receipt"`
				}
				if ok, err := database.Setting(t.Context(), "assistant.acceptance", &saved); !ok || err != nil || saved[h.Task].Answer == nil {
					t.Fatalf("no durable receipt: %v", err)
				}
				return *saved[h.Task].Answer
			}
			var sends atomic.Int32
			h.OnNode(assistantwire.DeviceSessionSend, func(_ string, _ json.RawMessage) (any, error) {
				sends.Add(1)
				return proto.SessionSendReceipt{OK: true}, nil
			})
			for _, method := range []string{proto.MethodSessionSendUnseen, proto.MethodSessionEchoStatus, mockSessionStart} {
				h.OnNode(method, func(string, json.RawMessage) (any, error) {
					t.Errorf("unexpected %s after confirmation", method)
					return nil, errors.New("unexpected transport")
				})
			}
			out := h.Accept()
			proof := read()
			if out.Code < 400 || !st.failed.Load() || sends.Load() != 1 || proof.ProbePhase != proto.SessionDeliveryDelivered || proof.ConfirmedAt.IsZero() ||
				!proof.RequiresRecipientCheck() || proof.Delivery != "pending" || !proof.NeedsReconcile || !proof.DecisionAskedAt.Equal(h.Asked) || proof.ProbeID == "" {
				t.Fatalf("missing original confirmation after interrupted save: %d %s %+v", out.Code, out.Body, proof)
			}
			worker := proto.Session{MachineID: h.Machine, SessionID: h.Session, Status: proto.StatusWorking, State: proto.StateWorking}
			if state == "offline" {
				h.List()
			} else {
				replacement := worker
				replacement.SessionID = "replacement"
				replacement.SetAliases([]string{h.Session})
				h.List(replacement)
			}
			h.Restart()
			h.Settle()
			settled := read()
			if settled.Delivery != "sent" || settled.NeedsReconcile || settled.ProbeID != proof.ProbeID || settled.Choice != proof.Choice ||
				!settled.ConfirmedAt.Equal(proof.ConfirmedAt) || !settled.PipelineResumePending || !h.Blocked() || sends.Load() != 1 {
				t.Fatalf("local settlement changed delivery evidence or consumed the continuation: %+v", settled)
			}
			h.Resume()
			if !read().PipelineResumePending || !h.Blocked() {
				t.Fatal("a missing or rebound worker resumed the pipeline")
			}
			h.List(worker)
			h.Restart()
			h.Resume()
			if r := read(); r.PipelineResumePending || h.Blocked() || sends.Load() != 1 || r.ProbeID != proof.ProbeID {
				t.Fatalf("original worker did not resume exactly once: sends=%d receipt=%+v", sends.Load(), r)
			}
			CheckDecisionRows(t, database, h.Task, "todo:decision@"+h.Asked.UTC().Format(time.RFC3339Nano))
		})
	}
}
