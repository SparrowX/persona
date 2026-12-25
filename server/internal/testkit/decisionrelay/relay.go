// Package decisionrelay exercises task answer routes against a live service
// and a test device. The service supplies its private state through Fixture.
//
//persona:layer testkit
package decisionrelay

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Scenario selects how the service records the initial owner question.
type Scenario int

const (
	Review Scenario = iota
	Deadline
	Database
)

type Ask struct {
	AcceptedAt time.Time
	Answer     *agentdelivery.DecisionAnswerReceipt
}

type Fixture struct {
	http.Handler
	TodoID, SessionID       string
	DecisionPrefix, Pending string
	AnswerNode              func(string, func(string, json.RawMessage) (any, error))
	FailSends               func(error)
	SetSessions             func(string, ...proto.Session)
	LinkBackup              func() error
	Round                   func() string
	Answer                  func(map[string]string) *httptest.ResponseRecorder
	ListedAsk               func() map[string]any
	Ask                     func() *Ask
	NeedsUser               func() bool
	WaitWorkEvents          func()
}

// CheckDelivery exercises stable per-session message IDs, uncertain sends,
// explicit refusals, transcript reconciliation and session replacement.
func CheckDelivery(t *testing.T, setup func(*testing.T, Scenario) Fixture) {
	t.Helper()
	t.Run("stable_client_msg_id_across_retries", func(t *testing.T) {
		for _, mode := range []string{"recommended_accept", "alternative_option"} {
			t.Run(mode, func(t *testing.T) {
				h := setup(t, Review)

				var sentIDs []string
				failNext := true
				sendReply := func(_ string, raw json.RawMessage) (any, error) {
					var p struct {
						ClientMsgID string `json:"client_msg_id"`
					}
					_ = json.Unmarshal(raw, &p)
					sentIDs = append(sentIDs, p.ClientMsgID)
					if failNext {
						failNext = false
						return nil, context.DeadlineExceeded
					}
					return map[string]any{"ok": true}, nil
				}
				h.AnswerNode(assistantwire.DeviceSessionSend, sendReply)
				h.AnswerNode(proto.MethodSessionSendUnseen, sendReply)
				h.AnswerNode(proto.MethodSessionEchoStatus, func(string, json.RawMessage) (any, error) {
					return proto.SessionEchoStatus{State: proto.EchoKnownUnseen}, nil
				})

				round := h.Round()
				send := func() *httptest.ResponseRecorder {
					if mode == "recommended_accept" {
						return h.Answer(map[string]string{"asked_at": round})
					}
					rec := httptest.NewRecorder()
					h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/todos/"+h.TodoID+"/asks/"+h.DecisionPrefix+round+"/answer",
						strings.NewReader(`{"option":"Kaede"}`)))
					return rec
				}

				if rec := send(); rec.Code != http.StatusAccepted && rec.Code != http.StatusOK {
					t.Fatalf("first attempt should record pending: %d %s", rec.Code, rec.Body)
				} else {
					var body struct {
						Delivered string `json:"delivered"`
					}
					_ = json.Unmarshal(rec.Body.Bytes(), &body)
					if body.Delivered != "pending" {
						t.Fatalf("first attempt did not report pending: %d %s", rec.Code, rec.Body)
					}
				}
				if rec := send(); rec.Code != http.StatusOK {
					t.Fatalf("retry attempt: %d %s", rec.Code, rec.Body)
				}
				if len(sentIDs) != 2 || !strings.HasPrefix(sentIDs[0], "task-decision:") ||
					!strings.Contains(sentIDs[0], ":s1:") || sentIDs[0] != sentIDs[1] {
					t.Fatalf("client_msg_ids = %q, want two identical session-scoped task-decision IDs", sentIDs)
				}
				h.WaitWorkEvents()
			})
		}
	})

	t.Run("echo_seen_reconciles_ambiguous_send", func(t *testing.T) {
		h := setup(t, Review)
		h.FailSends(context.DeadlineExceeded)

		var echoCalls atomic.Int32
		h.AnswerNode(proto.MethodSessionEchoStatus, func(_ string, raw json.RawMessage) (any, error) {
			var p proto.SessionEchoParams
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			if string(p.SessionID) != h.SessionID || !strings.HasPrefix(string(p.ClientMsgID), "task-decision:") {
				return nil, fmt.Errorf("unexpected echo params: %+v", p)
			}
			echoCalls.Add(1)
			return proto.SessionEchoStatus{State: proto.EchoSeen}, nil
		})

		rec := h.Answer(map[string]string{})
		if rec.Code != http.StatusOK {
			t.Fatalf("expected EchoSeen reconciliation to succeed, got %d %s", rec.Code, rec.Body)
		}
		if echoCalls.Load() != 1 {
			t.Fatalf("echoCalls = %d, want 1", echoCalls.Load())
		}
		if got := h.ListedAsk(); got != nil {
			t.Fatalf("ask still open after EchoSeen reconciliation: %+v", got)
		}
		if a := h.Ask(); a == nil || a.AcceptedAt.IsZero() {
			t.Fatalf("ask not accepted after EchoSeen reconciliation: %+v", a)
		}
		if h.NeedsUser() {
			t.Fatalf("supervision still needs_user after EchoSeen reconciliation")
		}
		h.WaitWorkEvents()
	})

	t.Run("refusal_skips_echo_probe", func(t *testing.T) {
		h := setup(t, Review)
		h.FailSends(&rpc.Error{Code: "dialog_open", Message: "a dialog is open"})

		var echoCalls atomic.Int32
		h.AnswerNode(proto.MethodSessionEchoStatus, func(string, json.RawMessage) (any, error) {
			echoCalls.Add(1)
			return proto.SessionEchoStatus{State: proto.EchoSeen}, nil
		})

		rec := h.Answer(map[string]string{})
		if rec.Code != http.StatusLocked {
			t.Fatalf("expected 423 dialog_open, got %d %s", rec.Code, rec.Body)
		}
		if echoCalls.Load() != 0 {
			t.Fatalf("echoCalls = %d on delivered=none refusal, want 0", echoCalls.Load())
		}
		if a := h.Ask(); a == nil || a.AcceptedAt.IsZero() || a.Answer == nil {
			t.Fatalf("dialog_open refusal rolled back the recorded answer: %+v", a)
		}
		h.WaitWorkEvents()
	})

	t.Run("echo_unknown_keeps_send_in_doubt_and_deadline_handled", func(t *testing.T) {
		h := setup(t, Deadline)
		h.FailSends(context.DeadlineExceeded)
		h.AnswerNode(proto.MethodSessionEchoStatus, func(string, json.RawMessage) (any, error) {
			return proto.SessionEchoStatus{State: proto.EchoUnknown}, nil
		})

		rec := h.Answer(map[string]string{})
		if rec.Code != http.StatusAccepted {
			t.Fatalf("expected a recorded pending receipt, got %d %s", rec.Code, rec.Body)
		}
		a := h.Ask()
		if a == nil || a.AcceptedAt.IsZero() || a.Answer == nil || a.Answer.Delivery != h.Pending {
			t.Fatalf("unexpected ask state after EchoUnknown: %+v", a)
		}
		h.WaitWorkEvents()
	})

	t.Run("free_text_route_db_reconciles_echo_seen", func(t *testing.T) {
		h := setup(t, Database)
		h.FailSends(context.DeadlineExceeded)
		h.AnswerNode(proto.MethodSessionEchoStatus, func(_ string, raw json.RawMessage) (any, error) {
			var p proto.SessionEchoParams
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			if !strings.HasPrefix(string(p.ClientMsgID), "task-decision:") {
				return nil, fmt.Errorf("unexpected client_msg_id %q", p.ClientMsgID)
			}
			return proto.SessionEchoStatus{State: proto.EchoSeen}, nil
		})

		round := h.Round()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/conv1/route",
			strings.NewReader(`{"todo_id":"`+h.TodoID+`","text":"Book Ryokan Hanami cleanly","asked_at":"`+round+`"}`)))
		if rec.Code != http.StatusOK {
			t.Fatalf("free-text route EchoSeen failed: %d %s", rec.Code, rec.Body)
		}
		if h.ListedAsk() != nil {
			t.Fatal("ask still listed after free-text EchoSeen reconciliation")
		}
		h.WaitWorkEvents()
	})

	t.Run("switched_session_cannot_receive_an_uncertain_answer", func(t *testing.T) {
		h := setup(t, Review)
		if err := h.LinkBackup(); err != nil {
			t.Fatal(err)
		}

		type sendAttempt struct {
			sessionID   string
			clientMsgID string
		}
		var attempts []sendAttempt
		failNext := true
		h.AnswerNode(assistantwire.DeviceSessionSend, func(_ string, raw json.RawMessage) (any, error) {
			var p struct {
				SessionID   string `json:"session_id"`
				ClientMsgID string `json:"client_msg_id"`
			}
			_ = json.Unmarshal(raw, &p)
			attempts = append(attempts, sendAttempt{sessionID: p.SessionID, clientMsgID: p.ClientMsgID})
			if failNext {
				failNext = false
				return nil, context.DeadlineExceeded
			}
			return map[string]any{"ok": true}, nil
		})

		round := h.Round()
		if rec := h.Answer(map[string]string{"asked_at": round}); rec.Code != http.StatusAccepted {
			t.Fatalf("first attempt to s1: %d %s", rec.Code, rec.Body)
		}
		h.SetSessions("box", proto.Session{
			SessionID: "s2", MachineID: "box", Cwd: "/code/app", Agent: "claude",
			Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: time.Now(),
			Capabilities: &proto.SessionCapabilities{Send: true, Read: true},
		})
		if rec := h.Answer(map[string]string{"asked_at": round}); rec.Code != http.StatusAccepted {
			t.Fatalf("replacement session settled the uncertain send: %d %s", rec.Code, rec.Body)
		}
		receipt := h.Ask().Answer
		if len(attempts) != 1 || attempts[0].sessionID != "s1" || receipt.ProbeSession != "s1" ||
			receipt.ProbeID != attempts[0].clientMsgID || !strings.Contains(receipt.ProbeID, ":s1:") {
			t.Fatalf("lost the original recipient or send key: %+v receipt=%+v", attempts, receipt)
		}
		h.WaitWorkEvents()
	})
}
