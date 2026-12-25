package clientop

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func RecordModelInput(ctx context.Context, receiptStore any, machine string, raw json.RawMessage) (any, error) {
	store, ok := receiptStore.(interface {
		RecordModelInput(context.Context, string, devicewire.ModelInputReport) error
	})
	if !ok {
		return nil, errors.New("model input receipt store unavailable")
	}
	var proof devicewire.ModelInputReport
	if json.Unmarshal(raw, &proof) != nil || !proof.Valid() {
		return nil, errors.New("invalid model input report")
	}
	return nil, store.RecordModelInput(ctx, machine, proof)
}

func messageModelInput(ctx context.Context, receiptStore any, op *db.ClientOp) devicewire.ModelInputState {
	store, ok := receiptStore.(interface {
		MessageModelInput(context.Context, string, string, string) (devicewire.ModelInputState, error)
	})
	machine, session := modelInputTarget(op.Target)
	if !ok || machine == "" || session == "" {
		return devicewire.ModelInputUnconfirmed
	}
	state, err := store.MessageModelInput(ctx, machine, session, op.ID)
	if err == nil && (state == devicewire.ModelInputRead || state == devicewire.ModelInputCancelled) {
		return state
	}
	return devicewire.ModelInputUnconfirmed
}

func modelInputTarget(raw json.RawMessage) (string, string) {
	var target struct{ Path string }
	if json.Unmarshal(raw, &target) != nil {
		return "", ""
	}
	path := strings.Split(strings.TrimPrefix(target.Path, "/api/v1/"), "/")
	switch {
	case len(path) == 4 && path[0] == "sessions" && path[3] == "messages":
		return path[1], path[2]
	case len(path) == 5 && path[0] == "machines" && path[2] == "sessions" && path[4] == "send":
		return path[1], path[3]
	}
	return "", ""
}

// WithModelInput projects the persisted consumption proof without changing the saved transport response.
func WithModelInput(ctx context.Context, store any, op *db.ClientOp, lang i18n.Lang) any {
	if op.Kind != "message" {
		return op
	}
	state := messageModelInput(ctx, store, op)
	reply := struct {
		*db.ClientOp
		ModelInput       devicewire.ModelInputState `json:"model_input"`
		ModelInputNotice string                     `json:"model_input_notice,omitempty"`
	}{ClientOp: op, ModelInput: state}
	if state == devicewire.ModelInputUnconfirmed {
		reply.ModelInputNotice = i18n.T(lang, "hub-send.model_input_unconfirmed")
	}
	return reply
}

// Match messageSendState: explicit none and legacy bodies without unknown/yes may retry; unknown stays ambiguous.
func MessageTypedNothing(status int, body []byte) bool {
	if status >= 200 && status < 300 {
		return false
	}
	var reply struct {
		Delivered string `json:"delivered"`
	}
	_ = json.Unmarshal(body, &reply)
	return reply.Delivered != "unknown" && reply.Delivered != "yes"
}
