//go:build !node_shard || node_codex

package node

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

func TestCodexSendSubmission(t *testing.T) {
	const text = "Check the synthetic example."
	// Full 8-outcome ConfirmSubmitted screen matrix lives in agentexec/codex/codexstart/submit_test.go.
	// Keep the *Node session.send routing, fallback paste/enter counts, and client_msg_id retry idempotency here.
	for _, route := range []string{"host prompt", "blocked fallback"} {
		t.Run(route, func(t *testing.T) {
			for _, outcome := range []string{"unchanged composer", "consumed"} {
				t.Run(outcome, func(t *testing.T) {
					n, f, _ := codexNode(t, proto.StatusBlocked)
					success := outcome == "consumed"
					codexConfirm = 50 * time.Millisecond
					if success {
						codexConfirm = 10 * time.Second
					}
					f.setScreen(cxPane, cxEmpty)
					fallback := route == "blocked fallback"
					if fallback {
						f.reply("agent.prompt", herdrFail{Code: "agent_blocked", Message: "interactive input required"})
					}
					ctx := t.Context()
					f.after(func(c herdrCall) {
						if fallback && c.Method == "pane.send_text" {
							f.setScreen(cxPane, cxBox(unpaste(str(c.Params["text"]))))
						}
						if (!fallback && c.Method == "agent.prompt") || (fallback && isKeys("enter")(c)) {
							if success {
								f.setScreen(cxPane, cxEmpty)
							} else {
								f.setScreen(cxPane, cxBox(text))
							}
						}
					})
					params := map[string]any{
						"session_id": cxID, "text": text, "client_msg_id": "synthetic-codex-submission",
					}
					_, err := n.handle(ctx, "session.send", mustJSON(params))
					if success {
						if err != nil {
							t.Fatalf("consumed message failed: %v", err)
						}
					} else if !maybeDelivered(err) {
						t.Fatalf("unconfirmed submission must be uncertain, got %v", err)
					}
					pastes, enters := 0, 0
					if fallback {
						pastes, enters = 1, 1
					}
					if got := len(f.trace("pane.send_text")); got != pastes {
						t.Errorf("paste count = %d, want %d", got, pastes)
					}
					if got := len(f.trace("pane.send_keys")); got != enters {
						t.Errorf("key count = %d, want %d; must not retry Enter or clear input", got, enters)
					}
					if !success {
						s, readErr := n.codexScreen(t.Context(), cxPane)
						if readErr != nil || s.View != screen.CodexComposer || s.Draft != text {
							t.Fatalf("draft changed: screen %+v, err %v", s, readErr)
						}
					}
					// The same uncertain request must not paste or submit again.
					before := len(f.trace("agent.prompt", "pane.send_text", "pane.send_keys"))
					_, retryErr := request(t, n, "session.send", params)
					if (!success && !maybeDelivered(retryErr)) || (success && retryErr != nil) {
						t.Errorf("retry changed delivery outcome: %v", retryErr)
					}
					if got := len(f.trace("agent.prompt", "pane.send_text", "pane.send_keys")); got != before {
						t.Errorf("retry typed again: calls %d -> %d", before, got)
					}
				})
			}
		})
	}
}

func TestCodexSendPreservesMatchingDraft(t *testing.T) {
	const text = "An earlier synthetic assistant message."
	n, f, _ := codexNode(t, proto.StatusIdle)
	f.setScreen(cxPane, cxBox(text))
	n.execution().Input().Typed(cxPane, text)
	_, err := request(t, n, "session.send", map[string]any{"session_id": cxID, "text": text})
	if refusalCode(err) != screen.InputDraft {
		t.Fatalf("matching prior text is not permission to submit a draft: %v", err)
	}
	if calls := f.trace("agent.prompt", "pane.send_text", "pane.send_keys"); len(calls) != 0 {
		t.Fatalf("pre-existing draft was touched: %v", calls)
	}
}

func TestCodexGoalPromptSubmission(t *testing.T) {
	const (
		text      = "Proceed with the agreed option."
		goalEmpty = "• Working (12s • esc to interrupt)\n" +
			"» Ask Codex to do anything\n" +
			"  GPT-6.2-Sol ultra · /private/tmp/project · Full Access ·\n" +
			"  Context 56% left · Main [default]\n" +
			"  ← for agents · ? for shortcuts                                           Pursuing goal (18m)\n"
		goalDraftPrefix = "• Working (12s • esc to interrupt)\n» "
		goalDraftSuffix = "\n  GPT-6.2-Sol ultra · /private/tmp/project\n" +
			"  ← for agents · ? for shortcuts                                           Goal achieved (30m)\n"
	)

	for _, route := range []string{"host prompt", "blocked fallback"} {
		t.Run(route, func(t *testing.T) {
			n, f, _ := codexNode(t, proto.StatusBlocked)
			codexConfirm = 5 * time.Second
			f.setScreen(cxPane, goalEmpty)
			fallback := route == "blocked fallback"
			if fallback {
				f.reply("agent.prompt", herdrFail{Code: "agent_blocked", Message: "interactive input required"})
			}
			submitted := false
			f.after(func(c herdrCall) {
				if fallback && c.Method == "pane.send_text" {
					f.setScreen(cxPane, goalDraftPrefix+unpaste(str(c.Params["text"]))+goalDraftSuffix)
				}
				if (!fallback && c.Method == "agent.prompt") || (fallback && isKeys("enter")(c)) {
					submitted = true
					f.setScreen(cxPane, goalEmpty)
				}
			})
			_, err := request(t, n, "session.send", map[string]any{
				"session_id": cxID, "text": text, "client_msg_id": "synthetic-goal-prompt-send",
			})
			if err != nil || !submitted {
				t.Fatalf("goal prompt send failed: err=%v submitted=%v", err, submitted)
			}
		})
	}

	t.Run("preserves_goal_draft", func(t *testing.T) {
		n, f, _ := codexNode(t, proto.StatusIdle)
		f.setScreen(cxPane, goalDraftPrefix+"unfinished local note"+goalDraftSuffix)
		_, err := request(t, n, "session.send", map[string]any{
			"session_id": cxID, "text": text, "client_msg_id": "synthetic-goal-draft-refusal",
		})
		if refusalCode(err) != screen.InputDraft {
			t.Fatalf("expected input_draft refusal for » composer draft, got %v", err)
		}
		if calls := f.trace("agent.prompt", "pane.send_text", "pane.send_keys"); len(calls) != 0 {
			t.Fatalf("pre-existing » draft was touched: %v", calls)
		}
	})
}
