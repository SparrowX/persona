package callerror

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type completedTestWrite struct{ error }

func (completedTestWrite) SessionWriteCompleted() bool { return true }
func (e completedTestWrite) Unwrap() error             { return e.error }

func TestSessionDeliveryOnlyUsesDefinitiveWriteEvidence(t *testing.T) {
	for _, tc := range []struct {
		name  string
		reply proto.SessionSendReceipt
		err   error
		want  proto.SessionDeliveryState
	}{
		{"ack", proto.SessionSendReceipt{OK: true}, nil, proto.SessionDeliveryDelivered},
		{"queue", proto.SessionSendReceipt{OK: true, Queued: true}, nil, proto.SessionDeliveryQueued},
		{"hold", proto.SessionSendReceipt{OK: true, Held: true}, nil, proto.SessionDeliveryQueued},
		{"computer wait", proto.SessionSendReceipt{OK: true, Waits: true}, nil, proto.SessionDeliveryQueued},
		{"compaction", proto.SessionSendReceipt{OK: true, Compact: true}, nil, proto.SessionDeliveryQueued},
		{"hub queue", proto.SessionSendReceipt{Delivered: "later"}, nil, proto.SessionDeliveryQueued},
		{"empty reply", proto.SessionSendReceipt{}, nil, proto.SessionDeliveryUnknown},
		{"duplicate without result", proto.SessionSendReceipt{OK: true, Duplicate: true}, nil, proto.SessionDeliveryUnknown},
		{"refusal reply", proto.SessionSendReceipt{Delivered: "none"}, nil, proto.SessionDeliveryRejected},
		{"validation before write", proto.SessionSendReceipt{}, rpc.NotSent(context.DeadlineExceeded), proto.SessionDeliveryNotSent},
		{"validation after write", proto.SessionSendReceipt{}, completedTestWrite{rpc.NotSent(context.DeadlineExceeded)}, proto.SessionDeliveryUnknown},
		{"unwritten", proto.SessionSendReceipt{}, rpc.ErrNotWritten, proto.SessionDeliveryNotSent},
		{"suspended before writing", proto.SessionSendReceipt{}, rpc.ErrSuspended, proto.SessionDeliveryNotSent},
		{"closed after possible dispatch", proto.SessionSendReceipt{}, rpc.ErrClosed, proto.SessionDeliveryUnknown},
		{"restart admission refusal", proto.SessionSendReceipt{}, &rpc.Error{Code: nodeproto.CodeRestarting}, proto.SessionDeliveryNotSent},
		{"restart transport text", proto.SessionSendReceipt{}, &rpc.Error{Code: "internal", Message: "the node is restarting"}, proto.SessionDeliveryUnknown},
		{"uncoded refusal", proto.SessionSendReceipt{}, &rpc.Error{Data: json.RawMessage(`{"delivered":"none"}`)}, proto.SessionDeliveryRejected},
		{"legacy dialog", proto.SessionSendReceipt{}, &rpc.Error{Code: "dialog_open"}, proto.SessionDeliveryRejected},
		{"partially typed dialog", proto.SessionSendReceipt{}, &rpc.Error{Code: "dialog_open", Data: json.RawMessage(`{"delivered":"unknown"}`)}, proto.SessionDeliveryUnknown},
		{"ambiguous error", proto.SessionSendReceipt{}, errors.New("connection closed"), proto.SessionDeliveryUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := SessionDelivery(tc.reply, tc.err); got != tc.want {
				t.Fatalf("delivery = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSessionDeliveryEchoCannotAuthorizeResendOfOwnedQueue(t *testing.T) {
	for _, state := range []proto.SessionDeliveryState{proto.SessionDeliverySubmitted, proto.SessionDeliveryUnknown, proto.SessionDeliveryQueued} {
		if got := ReconcileSessionDelivery(state, proto.EchoSeen); got != proto.SessionDeliveryDelivered {
			t.Fatalf("positive echo on %q gave %q", state, got)
		}
		want := proto.SessionDeliveryNotSent
		if state == proto.SessionDeliveryQueued {
			want = state
		}
		if got := ReconcileSessionDelivery(state, proto.EchoKnownUnseen); got != want {
			t.Fatalf("negative echo on %q gave %q, want %q", state, got, want)
		}
	}
}

func TestA2ANoDeliveryPreservesDeliveredUnknownOverOfflineCodes(t *testing.T) {
	for _, code := range []string{devicewire.CodeMachineOffline, devicewire.CodeNoDevice} {
		err := &rpc.Error{Code: code, Message: "offline after side effect", Data: json.RawMessage(`{"delivered":"unknown"}`)}
		if A2ANoDelivery(err) {
			t.Fatalf("A2ANoDelivery(%s with delivered=unknown) = true, want false", code)
		}
		if got := SessionDelivery(proto.SessionSendReceipt{}, err); got != proto.SessionDeliveryUnknown {
			t.Fatalf("SessionDelivery(%s with delivered=unknown) = %s, want unknown", code, got)
		}
	}
}
