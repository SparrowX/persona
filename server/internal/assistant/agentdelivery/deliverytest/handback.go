// Package deliverytest exercises decision recovery across manager restarts.
//
//persona:layer testkit
package deliverytest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	relayKey         = "assistant.relay"
	mockSessionStart = "session.start" // matches assistantwire.DeviceSessionStart for testkit node stubs
)

type interruptedRejection struct {
	database   *db.DB
	stopped    atomic.Bool
	failOutbox bool
}

func (st *interruptedRejection) CompareSettingRevision(ctx context.Context, key string, rev int64, v any) (int64, bool, error) {
	if st.failOutbox && key == relayKey {
		if raw, _ := json.Marshal(v); strings.Contains(string(raw), "undelivered|") {
			st.stopped.Store(true)
			return 0, false, errors.New("decision handback admission failed")
		}
	}
	return st.database.CompareSettingRevision(ctx, key, rev, v)
}

// Lose the acknowledgment immediately after the first rejection commit,
// before the manager can enqueue the handback.
func (st *interruptedRejection) PutAcceptanceSettings(ctx context.Context, asks, outside any) error {
	if err := st.database.PutAcceptanceSettings(ctx, asks, outside); err != nil {
		return err
	}
	if st.failOutbox {
		return nil
	}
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
		if a.Answer != nil && a.Answer.Rejected() && st.stopped.CompareAndSwap(false, true) {
			return errors.New("interrupted after rejection commit")
		}
	}
	return nil
}

type NodeReply = func(string, json.RawMessage) (any, error)

// Handback connects the real HTTP, acceptance-book, replay and digest
// boundaries. Only the transport reply and database interruption are faked.
type Handback struct {
	Task, Machine, Session, Choice string
	AskedAt                        time.Time
	OnNode                         func(string, NodeReply)
	List                           func(...proto.Session)
	Note                           func() string // what the answered card says
	Relay                          func()        // the owner's choice reaches the Agent through the supervisor's conversation
	End                            func()        // the supervisor ends the round
	Accept                         func() *httptest.ResponseRecorder
	AskAgain                       func() bool
	Pending                        func() bool
	Restart                        func()
	Replay                         func()
	Reconnect                      func() // the sweep of a hub that has just connected
	Told                           func() []assistantwire.TodoAnswerDelivery
	Wake                           func()
	Receipt                        func() *agentdelivery.DecisionAnswerReceipt
	Sent                           func() []map[string]any
}

func CheckHandbackRestart(t *testing.T, open func(testing.TB) *db.DB, wait func(testing.TB, string, func() bool),
	setup func(*testing.T, *db.DB, platform.Store, proto.StopCause) Handback) {
	t.Helper()
	for _, fault := range []string{"send_commit_loss", "send_outbox_failure", "resume_commit_loss", "resume_outbox_failure", "preflight_commit_loss", "preflight_outbox_failure"} {
		t.Run(fault, func(t *testing.T) {
			t.Setenv("PERSONA_RELAY_ROW_WRITES", "0")
			st := &interruptedRejection{database: open(t), failOutbox: strings.HasSuffix(fault, "_outbox_failure")}
			var attempts, wakes atomic.Int32
			var stop proto.StopCause
			wantReason, wantSends, wantWakes := proto.CodeAgentStopped, int32(1), int32(0)
			switch {
			case strings.HasPrefix(fault, "resume_"):
				stop, wantReason, wantSends, wantWakes = proto.StopIdle, "resume_not_allowed", 0, 1
			case strings.HasPrefix(fault, "preflight_"):
				// A user stop forbids an automatic wake even though the node is online.
				stop, wantReason, wantSends = proto.StopUser, "resume_not_allowed", 0
			}
			h := setup(t, st.database, platformtest.OverrideDB(st.database, st), stop)
			for _, method := range []string{devicewire.MethodResumeSessionOnce, mockSessionStart} {
				h.OnNode(method, func(machine string, raw json.RawMessage) (any, error) {
					wakes.Add(1)
					var params map[string]any
					if json.Unmarshal(raw, &params) != nil || machine != h.Machine || params["resume_session_id"] != h.Session || params["prompt"] != nil {
						t.Errorf("unexpected resume request: %s %s", machine, raw)
					}
					return nil, &rpc.Error{Code: "resume_not_allowed", Message: "the original worker cannot resume"}
				})
			}
			for _, method := range []string{assistantwire.DeviceSessionSend, proto.MethodSessionSendUnseen} {
				h.OnNode(method, func(string, json.RawMessage) (any, error) {
					attempts.Add(1)
					return nil, &rpc.Error{Code: proto.CodeAgentStopped, Message: "the worker stopped"}
				})
			}
			wantHTTP := http.StatusAccepted
			if st.failOutbox || stop == proto.StopUser {
				wantHTTP = http.StatusServiceUnavailable
			}
			if out := h.Accept(); out.Code != wantHTTP || !st.stopped.Load() {
				t.Fatalf("interruption: HTTP %d %s, injection=%v", out.Code, out.Body, st.stopped.Load())
			}
			if !st.failOutbox && h.Pending() {
				t.Fatal("the first manager handed back the answer after the interrupted commit")
			}
			if st.failOutbox && h.AskAgain() {
				t.Fatal("a new ask replaced a handback whose outbox write failed")
			}
			for _, g := range readPending(t, st.database) {
				if g.Todo == h.Task && g.Handoff {
					t.Fatal("the interrupted handback entered the durable outbox")
				}
			}
			h.Restart()
			intent := h.Receipt()
			if intent == nil || !intent.Sweepable() || !intent.Rejected() || intent.HandbackReason != wantReason || intent.Resume.Submitted != (wantWakes > 0) ||
				!intent.DecisionAskedAt.Equal(h.AskedAt) || intent.ProbeID == "" || intent.PipelineResumePending ||
				intent.ProbeMachine != h.Machine || intent.ProbeSession != h.Session || stop != "" && string(intent.Resume.Entity) != h.Session {
				t.Fatalf("missing original handback: %+v", intent)
			}
			h.Replay()
			wait(t, "stopped recipient handed back", func() bool { return h.Receipt().Delivery == "none" })
			for range 2 {
				h.Replay()
				h.Wake()
			}
			h.Restart()
			h.Replay()
			h.Wake()
			receipt := h.Receipt()
			handoffs := 0
			for _, send := range h.Sent() {
				if text, _ := send["text"].(string); strings.Contains(text, "signal=idle") {
					handoffs += strings.Count(text, h.Choice)
				}
			}
			if receipt.Delivery != "none" || receipt.PipelineResumePending || receipt.Sweepable() || handoffs != 1 ||
				attempts.Load() != wantSends || wakes.Load() != wantWakes {
				t.Fatalf("handbacks=%d agent calls=%d wakes=%d receipt=%+v", handoffs, attempts.Load(), wakes.Load(), receipt)
			}
		})
	}
}

func CheckDecisionRows(t *testing.T, database *db.DB, id, askID string) {
	t.Helper()
	rows, err := database.ListTodoDecisions(t.Context(), id, true)
	if err != nil {
		t.Fatal(err)
	}
	rows = slices.DeleteFunc(rows, func(row db.TodoDecisionRow) bool { return row.AskID != askID })
	if len(rows) != 1 {
		t.Fatalf("round decisions: %+v", rows)
	}
}
