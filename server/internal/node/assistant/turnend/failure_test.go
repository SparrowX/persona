package turnend_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/assistant/turnend"
	"github.com/nwverse/persona/server/internal/proto"
)

const overflowText = "prompt length 1202961 exceeds max length 1040384"

func asWritten(s string) string { return s }

// #24951: turnend.Failure classifies context-overflow wording as TurnErrorUser exactly like the image-limit
// class (same non-retry semantics), while 500/429/command-too-long/output-token text keeps no wording-derived kind
// and an auth line is still the user's to fix via the auth words.
func TestAssistantTurnFailureContextOverflow(t *testing.T) {
	for _, tc := range []struct {
		name     string
		result   string
		wantKind string
	}{
		{"classic line", "Prompt is too long", proto.TurnErrorUser},
		{"classic line capitalized with suffix", "Prompt is too long · automatic compaction failed", proto.TurnErrorUser},
		{"numeric gateway fixture", "API Error: 400 " + overflowText, proto.TurnErrorUser},
		{"numeric gateway raw", overflowText, proto.TurnErrorUser},
		{"context code", "context_length_exceeded", proto.TurnErrorUser},
		{"maximum context length", "maximum context length is 200000 tokens", proto.TurnErrorUser},
		{"context window exceeded", "context window exceeded by the request", proto.TurnErrorUser},
		{"auth still user", "Invalid API key · Fix external API key", proto.TurnErrorUser},
		{"500 no wording kind", "API Error: 500 internal server error", ""},
		{"429 no wording kind", "API Error: 429 Too Many Requests", ""},
		{"command too long no kind", "command too long", ""},
		{"line too long no kind", "line too long", ""},
		{"output token limit no kind", "API Error: 400 max_tokens 1000000 exceeds the maximum output token limit of 64000", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text, kind := turnend.Failure(true, tc.result, nil, asWritten)
			if text == "" {
				t.Fatal("expected the failed turn's text to be retained")
			}
			if kind != tc.wantKind {
				t.Fatalf("turnend.Failure(%q) kind = %q, want %q", tc.result, kind, tc.wantKind)
			}
		})
	}
}

// A normal one-line reply that merely starts with the canonical marker's words ("Prompt is too long means …")
// is an answer, not a failed turn: with no is_error flag the result gate must reject it via the strict anchored
// CutOff/ErrorOnlyText matcher, so the server never writes turn_error for it and the web adds no error card (#24951).
func TestAssistantTurnFailurePromptTooLongProseIsAnAnswer(t *testing.T) {
	prose := "Prompt is too long means your request exceeds the model window."
	if text, kind := turnend.Failure(false, prose, nil, asWritten); text != "" || kind != "" {
		t.Fatalf("the explanatory sentence was classified as a turn failure: text=%q kind=%q", text, kind)
	}
	// The canonical bare marker and the full compaction-failed suffix still fail the turn even without is_error.
	for _, result := range []string{
		"Prompt is too long",
		"Prompt is too long · automatic compaction failed: no assistant message in summarization response",
	} {
		text, kind := turnend.Failure(false, result, nil, asWritten)
		if text == "" || kind != proto.TurnErrorUser {
			t.Fatalf("canonical marker %q: text=%q kind=%q, want a user turn error", result, text, kind)
		}
	}
}
