package kbtools

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

func TestSearchToolQueueTimeoutReturnsTheQueueMessage(t *testing.T) {
	oldBudget := kbSearchBudget
	kbSearchBudget = time.Nanosecond
	t.Cleanup(func() { kbSearchBudget = oldBudget })

	h := newHost(t)
	c := New(h)
	_, err := c.Tool(context.Background(), "kb_search", json.RawMessage(`{"query":"queue-timeout-canary"}`))
	if err == nil {
		t.Fatal("an expired search admission unexpectedly succeeded")
	}
	want := i18n.T(c.host.Lang(context.Background()), "assistant-kb_tools.search_queue_timeout")
	if err.Error() != want {
		t.Fatalf("queue error = %q, want %q", err.Error(), want)
	}
}

func TestSearchToolParentCancellationIsReturned(t *testing.T) {
	h := newHost(t)
	c := New(h)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := c.Tool(ctx, "kb_search", json.RawMessage(`{"query":"parent-cancel-canary"}`))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("parent cancellation error = %v, want context.Canceled", err)
	}
}
