package callerror

import (
	"errors"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// SessionDelivery classifies one write for all durable input routes. An
// unrecognized reply or error is not evidence that a second write is safe.
func SessionDelivery(reply proto.SessionSendReceipt, err error) proto.SessionDeliveryState {
	if err != nil {
		return sessionDeliveryError(err)
	}
	if reply.Queued || reply.Held || reply.Waits || reply.Compact {
		return proto.SessionDeliveryQueued
	}
	switch reply.Delivered {
	case "yes":
		return proto.SessionDeliveryDelivered
	case "later", "queued", "kept", "pending":
		return proto.SessionDeliveryQueued
	case "none":
		return proto.SessionDeliveryRejected
	case "":
		if reply.OK && !reply.Duplicate {
			return proto.SessionDeliveryDelivered
		}
	}
	return proto.SessionDeliveryUnknown
}

func sessionDeliveryError(err error) proto.SessionDeliveryState {
	var wrote interface{ SessionWriteCompleted() bool }
	if errors.As(err, &wrote) && wrote.SessionWriteCompleted() {
		return proto.SessionDeliveryUnknown
	}
	switch Delivered(err) {
	case "yes":
		return proto.SessionDeliveryDelivered
	case "unknown":
		return proto.SessionDeliveryUnknown
	case "later", "queued", "kept", "pending":
		return proto.SessionDeliveryQueued
	}
	if errors.Is(err, rpc.ErrNotSent) || errors.Is(err, rpc.ErrNotWritten) || errors.Is(err, rpc.ErrSuspended) ||
		errors.Is(err, apierr.ErrOffline) || errors.Is(err, assistantwire.ErrNoDevice) {
		return proto.SessionDeliveryNotSent
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		switch re.Code {
		case devicewire.CodeMachineOffline, devicewire.CodeNoDevice, devicewire.CodeNodeReconnecting, nodeproto.CodeRestarting:
			return proto.SessionDeliveryNotSent
		case proto.CodeAgentStopped, "dialog_open", "input_draft", "not_delivered":
			return proto.SessionDeliveryRejected
		}
	}
	if Delivered(err) == "none" {
		return proto.SessionDeliveryRejected
	}
	return proto.SessionDeliveryUnknown
}

// ReconcileSessionDelivery applies evidence about the original message key.
// KnownUnseen can authorize a guarded retry of an uncertain submission. It
// cannot cancel a queue the receiver already acknowledged owning.
func ReconcileSessionDelivery(state proto.SessionDeliveryState, echo proto.SessionEchoState) proto.SessionDeliveryState {
	if !state.AwaitingReceipt() {
		return state
	}
	if echo == proto.EchoSeen {
		return proto.SessionDeliveryDelivered
	}
	if state == proto.SessionDeliveryQueued {
		return state
	}
	if echo == proto.EchoKnownUnseen {
		return proto.SessionDeliveryNotSent
	}
	return proto.SessionDeliveryUnknown
}
