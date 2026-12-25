package managerhost

import (
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ClassifyBusError gives the hub's coded errors back their kind: a machine the hub does not have, one that is
// offline, a node link that dropped, a stale snapshot. Other errors (a node's own coded refusal among them) stay
// *rpc.Error, as they were on the hub.
func ClassifyBusError(err error) (message, code, reason string, kind error, ok bool) {
	var re *rpc.Error
	if !errors.As(err, &re) || buswire.DeliveredUnknown(re) {
		return "", "", "", nil, false
	}
	message, code = re.Message, re.Code
	switch re.Code {
	case assistantwire.CodeNoDevice:
		kind = assistantwire.ErrNoDevice
	case assistantwire.CodeMachineOffline:
		kind = apierr.ErrOffline
	case assistantwire.CodeNodeClosed:
		kind = rpc.ErrClosed
	case assistantwire.CodeStaleSnapshot:
		kind = assistantwire.ErrStaleSnapshot
	default:
		return "", "", "", nil, false
	}
	var data struct {
		Reason string `json:"reason"`
	}
	if len(re.Data) > 0 {
		_ = json.Unmarshal(re.Data, &data)
	}
	return message, code, data.Reason, kind, true
}
