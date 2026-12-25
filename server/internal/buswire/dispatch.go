package buswire

import (
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/rpc"
)

// EncodeDispatchError keeps a local pre-write refusal across the bus. A
// timeout alone, or a refusal of the input after a start, is insufficient.
func EncodeDispatchError(original, coded error) error {
	if coded == nil || errors.Is(original, rpc.ErrDropped) ||
		!errors.Is(original, rpc.ErrNotSent) && !errors.Is(original, rpc.ErrNotWritten) {
		return coded
	}
	reply := rpc.Error{Message: coded.Error()}
	if existing, ok := errors.AsType[*rpc.Error](coded); ok {
		reply = *existing
	}
	data := map[string]json.RawMessage{}
	if len(reply.Data) != 0 && (json.Unmarshal(reply.Data, &data) != nil || data == nil) {
		return coded
	}
	if prior := data["delivered"]; prior != nil && string(prior) != `"none"` {
		return coded
	}
	data["delivered"] = json.RawMessage(`"none"`)
	data["not_dispatched"] = json.RawMessage("true")
	reply.Data, _ = json.Marshal(data)
	return &reply
}

// NotDispatched recognizes only an explicit refusal before the node call.
// Older peers can still interpret the ordinary delivery field on its own.
func NotDispatched(err error) bool {
	var data struct {
		Delivered     string `json:"delivered"`
		NotDispatched bool   `json:"not_dispatched"`
	}
	re, ok := errors.AsType[*rpc.Error](err)
	return ok && json.Unmarshal(re.Data, &data) == nil && data.NotDispatched && data.Delivered == "none"
}

// DeliveredUnknown reports whether err explicitly marks the outcome as unknown
// (for example after a durable or device-level side effect already occurred).
func DeliveredUnknown(err error) bool {
	var data struct {
		Delivered string `json:"delivered"`
	}
	re, ok := errors.AsType[*rpc.Error](err)
	return ok && len(re.Data) != 0 && json.Unmarshal(re.Data, &data) == nil && data.Delivered == "unknown"
}
