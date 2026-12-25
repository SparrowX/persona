//go:build orcaiso

package orcahost

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/orcart"
)

// Live check of once-only bot item message delivery (#41191 / #41352) against a real isolated Orca: sending the same
// card's answer repeatedly — while queued, at rest, and after an Orca restart — delivers it once; the same card id into
// another chat or with other words conflicts; a new card id with the same words goes through once more.
func TestOrcaIsolatedItemAnswerOnce(t *testing.T) {
	o := orcaisotest.Start(t)
	first, second := o.ChatAgent(t, "omp", true), o.ChatAgent(t, "grok", false)
	ctx, cancel := context.WithTimeout(context.Background(), 240*time.Second)
	defer cancel()
	const one, two = "persona-3f0c9a52-1d7e-4b86-a0c4-5e2d8b7f6a19", "persona-3f0c9a52-1d7e-4b86-a0c4-5e2d8b7f6a20"
	for id, agent := range map[string]string{one: "omp", two: "grok"} {
		if err := o.Client.CreateChat(ctx, id, "", "id:"+o.Space, agent, "start", nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	wait := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(25 * time.Second); !ok(); <-time.After(50 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("timed out waiting for %s; agents got %q and %q", what, first.Got(), second.Got())
			}
		}
	}
	wait("both chats start", func() bool { return len(first.Got()) == 1 && len(second.Got()) == 1 })
	shown := func(chat, words string) int {
		p, err := o.Client.History(ctx, chat, "", 200)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, it := range p.Items {
			b, _ := json.Marshal(it)
			n += strings.Count(string(b), words)
		}
		return n
	}
	answer := func(chat, card, words string) error {
		return NewBridge(o.Client, nil, startLocal{}, t.Logf).postItemMessage(ctx, orcawire.BotAnswer{Card: card, Chat: chat, Words: words})
	}
	errCode := func(err error) string {
		var e *orcart.Error
		switch {
		case err == nil:
			return "ok"
		case errors.As(err, &e):
			return e.Code
		}
		return err.Error()
	}

	// Same card id replayed three times while queued -> accepted and deduplicated.
	for range 3 {
		if err := answer(one, "a1", "answer-one"); err != nil {
			t.Fatalf("send a1 into one: %v", err)
		}
	}
	// Same card id in another chat or with other words -> conflict, nothing delivered.
	if got := errCode(answer(two, "a1", "answer-one")); got != "agent_session_operation_conflict" {
		t.Fatalf("a1 into two = %q, want agent_session_operation_conflict", got)
	}
	if got := errCode(answer(one, "a1", "answer-other")); got != "agent_session_operation_conflict" {
		t.Fatalf("a1 other words = %q, want agent_session_operation_conflict", got)
	}
	first.End(t)
	wait("first answer delivered after turn", func() bool { return len(first.Got()) >= 2 })
	if err := answer(one, "a1", "answer-one"); err != nil {
		t.Fatalf("replay a1 while running: %v", err)
	}
	first.End(t)
	// Replay at rest and after an Orca restart -> still delivered once.
	if err := answer(one, "a1", "answer-one"); err != nil {
		t.Fatalf("replay a1 at rest: %v", err)
	}
	o.Restart(t)
	if err := answer(one, "a1", "answer-one"); err != nil {
		t.Fatalf("replay a1 after Orca restart: %v", err)
	}
	if got := errCode(answer(two, "a1", "answer-one")); got != "agent_session_operation_conflict" {
		t.Fatalf("a1 into two after restart = %q, want agent_session_operation_conflict", got)
	}
	// A second card with the same words goes through once more.
	if err := answer(one, "a2", "answer-one"); err != nil {
		t.Fatalf("send a2: %v", err)
	}
	wait("second card answer delivered", func() bool { return len(first.Got()) >= 3 })
	first.End(t)
	if got := first.Got(); len(got) != 3 {
		t.Fatalf("first agent got %q, want 3 messages", got)
	}
	if got := second.Got(); len(got) != 1 {
		t.Fatalf("second agent got %q, want 1 message", got)
	}
	if n := shown(one, "answer-one"); n != 2 {
		t.Fatalf("chat one shows answer-one %d times, want 2 (a1 once, a2 once)", n)
	}
}
