package deliverytest

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/northstar"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// CheckWakeDowngradeThroughHub runs a stored wake through the same bus and node
// codecs used by a separate manager. setOnline switches the hub's node peer.
func CheckWakeDowngradeThroughHub(t *testing.T, machine string, connect func(*testing.T,
	func(context.Context, string, json.RawMessage) (any, error)) (func(context.Context, assistantwire.DeviceCall) (json.RawMessage, error), func(bool))) {
	t.Helper()
	for _, ambiguous := range []bool{false, true} {
		name := "first-write-refused-by-hub"
		if ambiguous {
			name = "previous-write-uncertain"
		}
		t.Run(name, func(t *testing.T) {
			const recipient, answerKey = "session-a", "decision-answer-key"
			var oldNode atomic.Bool
			var keyedCalls, legacyOpens, answers atomic.Int32
			var issuedKey atomic.Pointer[string]
			busCall, setOnline := connect(t, func(_ context.Context, method string, raw json.RawMessage) (any, error) {
				var p map[string]any
				if err := json.Unmarshal(raw, &p); err != nil {
					return nil, err
				}
				switch method {
				case devicewire.MethodResumeSessionOnce:
					keyedCalls.Add(1)
					key, _ := p["resume_key"].(string)
					issuedKey.Store(&key)
					if key == "" || p["resume_session_id"] != recipient || p["prompt"] != nil {
						t.Errorf("unexpected keyed wake %s", raw)
					}
					if oldNode.Load() {
						return nil, &rpc.Error{Message: "unknown method " + method}
					}
					return nil, &rpc.Error{Code: proto.CodeStartOutcomeUnknown, Message: "wake reply was lost"}
				case mockSessionStart:
					legacyOpens.Add(1)
					if p["resume_session_id"] != recipient || p["resume_key"] != nil || p["prompt"] != nil {
						t.Errorf("unexpected legacy wake %s", raw)
					}
					return map[string]any{"session": proto.Session{SessionID: recipient}}, nil
				case assistantwire.DeviceSessionSend:
					answers.Add(1)
					if p["session_id"] != recipient || p["client_msg_id"] != answerKey || legacyOpens.Load() != 1 {
						t.Errorf("unexpected legacy answer %s", raw)
					}
					return proto.SessionSendReceipt{OK: true}, nil
				default:
					return nil, &rpc.Error{Message: "unknown method " + method}
				}
			})
			call := func(ctx context.Context, machine, method string, params, out any) error {
				raw, err := json.Marshal(params)
				if err != nil {
					return err
				}
				got, err := busCall(ctx, assistantwire.DeviceCall{Device: machine, Method: method, Params: raw})
				if err != nil {
					return err
				}
				return json.Unmarshal(got, out)
			}
			r := agentdelivery.DecisionAnswerReceipt{Delivery: "pending"}
			var saved []byte
			persist := func(_, next *agentdelivery.DecisionAnswerReceipt) (err error) {
				saved, err = json.Marshal(next)
				return err
			}
			ctx := r.WithProbe(t.Context(), persist)
			if err := agentdelivery.PrepareDecisionResume(ctx, machine, recipient, recipient, answerKey); err != nil {
				t.Fatal(err)
			}
			afterWrite := func(_ string, err error) error { return err }
			wake := func(ctx context.Context) error {
				return agentdelivery.StartDecisionSession(ctx, machine, mockSessionStart, map[string]any{"resume_session_id": recipient, "resume_automatic": true}, false, call,
					func(err error) bool { return northstar.ErrCode(err) == proto.CodeStartOutcomeUnknown }, afterWrite)
			}
			if ambiguous {
				if err := wake(ctx); northstar.ErrCode(err) != proto.CodeStartOutcomeUnknown || !r.Resume.Submitted || keyedCalls.Load() != 1 {
					t.Fatalf("unconfirmed wake: %v, submission=%+v", err, r.Resume)
				}
			}
			setOnline(false)
			before := keyedCalls.Load()
			if err := wake(ctx); !errors.Is(err, apierr.ErrOffline) || keyedCalls.Load() != before || r.Resume.Submitted != ambiguous {
				t.Fatalf("offline should leave the earlier submission evidence intact: %v, submission=%+v, node calls=%d", err, r.Resume, keyedCalls.Load())
			}
			key := r.Resume.Key
			var restored agentdelivery.DecisionAnswerReceipt
			if err := json.Unmarshal(saved, &restored); err != nil || restored.Resume.Key != key || key == "" {
				t.Fatalf("lost durable wake key: %+v, %v", restored.Resume, err)
			}
			ctx = restored.WithProbe(t.Context(), persist)
			oldNode.Store(true)
			setOnline(true)
			err := wake(ctx)
			if keyedCalls.Load() != before+1 || *issuedKey.Load() != string(key) {
				t.Fatalf("old node did not receive the original resume key: %v, %v", issuedKey.Load(), err)
			}
			if ambiguous {
				if err == nil || legacyOpens.Load() != 0 || answers.Load() != 0 || !restored.Resume.Submitted {
					t.Fatalf("uncertain wake downgraded: opens=%d answers=%d err=%v", legacyOpens.Load(), answers.Load(), err)
				}
				return
			}
			if err != nil || legacyOpens.Load() != 1 || !restored.Resume.Ready {
				t.Fatalf("proved unwritten wake did not downgrade: opens=%d err=%v", legacyOpens.Load(), err)
			}
			params := map[string]any{"session_id": recipient, "client_msg_id": answerKey}
			if err := agentdelivery.SendTaskMessage(ctx, machine, assistantwire.DeviceSessionSend, params, call, afterWrite); err != nil || answers.Load() != 1 {
				t.Fatalf("legacy delivery: answers=%d err=%v", answers.Load(), err)
			}
		})
	}
}
