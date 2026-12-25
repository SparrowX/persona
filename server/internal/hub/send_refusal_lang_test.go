package hub

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/hub/clientop/clientoptest"
)

func deliverRefusal(t *testing.T, ctx context.Context, name string, reject func(context.Context) error) (int, []byte) {
	h := newTestHub(t)
	pipeNode(t, h, "box", reject)
	if name != "" {
		h.byID["box"].setName(name)
	}
	status, body, _ := h.deliverOnce(ctx, h.byID["box"], map[string]any{"session": "s1", "text": "hi"})
	return status, body
}

func TestSendRefusalSaysWhyInTheRequestLanguage(t *testing.T) {
	clientoptest.CheckSendRefusalSaysWhyInTheRequestLanguage(t, deliverRefusal)
}

func TestSendNotDeliveredRefusalLocalized(t *testing.T) {
	clientoptest.CheckSendNotDeliveredRefusalLocalized(t, deliverRefusal, "终端上的这个对话框太长，读不全（这台电脑的终端一次只能读回 8 KB），这次什么都没按：在电脑上回答。") // node/hosts.go dialogCutMessage
}
