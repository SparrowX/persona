package devicewire

import "github.com/nwverse/persona/server/internal/wireids"

// ModelInputState is the node's evidence for one app message. It is independent
// of transport acceptance and of whether the model has answered.
type ModelInputState string

const (
	ModelInputRead        ModelInputState = "read"
	ModelInputUnconfirmed ModelInputState = "unconfirmed"
	ModelInputCancelled   ModelInputState = "cancelled"
)

type ModelInputReport struct {
	ClientMsgID wireids.ClientMsgID `json:"client_msg_id"`
	State       ModelInputState     `json:"state"`
	ModelLine   string              `json:"model_line,omitempty"`
}

func (r ModelInputReport) Valid() bool {
	if r.ClientMsgID == "" || len(r.ClientMsgID) > 512 || len(r.ModelLine) > 256 {
		return false
	}
	switch r.State {
	case ModelInputRead:
		return r.ModelLine != ""
	case ModelInputUnconfirmed, ModelInputCancelled:
		return r.ModelLine == ""
	default:
		return false
	}
}
