package managerhost

import (
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// FinishDeviceCall preserves the zero-dispatch evidence of a bus call that never reached the node.
func FinishDeviceCall(method string, out json.RawMessage, err error, classify func(error) error, tracks func(string) bool) (json.RawMessage, error) {
	mark := func(err error) error {
		if tracks(method) {
			return rpc.NotSent(err)
		}
		return err
	}
	if errors.Is(err, bus.ErrOffline) {
		return nil, mark(err)
	}
	if buswire.NotDispatched(err) {
		return out, mark(classify(err))
	}
	return out, classify(err)
}

// RecoveryUnavailable says a zero-turn recovery switch wrote a durable side effect before the conversation read failed.
func RecoveryUnavailable(sideEffect bool, refusal error) error {
	if sideEffect {
		return errors.New("logical conversation unavailable after recovery switch")
	}
	return refusal
}
