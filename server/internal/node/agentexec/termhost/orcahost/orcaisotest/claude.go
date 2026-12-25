//go:build orcaiso

package orcaisotest

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type standinUsage struct {
	InputTokens          int `json:"input_tokens"`
	OutputTokens         int `json:"output_tokens"`
	CacheCreationTokens  int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens int `json:"cache_read_input_tokens"`
}

type standinContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type standinMessage struct {
	ID           string           `json:"id"`
	Type         string           `json:"type"`
	Role         string           `json:"role"`
	Model        string           `json:"model"`
	StopReason   *string          `json:"stop_reason"`
	StopSequence *string          `json:"stop_sequence"`
	Usage        standinUsage     `json:"usage"`
	Content      []standinContent `json:"content"`
}

// ClaudeStandIn is a stand-in Anthropic Messages API: each turn is answered with one sentence, Claude Code's
// prompt-suggestion request (its last message starts "[SUGGESTION MODE") with suggestion. TurnCount counts the turns.
type ClaudeStandIn struct {
	*httptest.Server
	mu    sync.Mutex
	turns int
}

func NewClaudeStandIn(t *testing.T, suggestion string) *ClaudeStandIn {
	t.Helper()
	s := &ClaudeStandIn{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("content-type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/count_tokens"):
			_, _ = w.Write([]byte(`{"input_tokens":12}`))
			return
		case !strings.HasSuffix(r.URL.Path, "/v1/messages"):
			_, _ = w.Write([]byte(`{}`))
			return
		}
		var body struct {
			Model    string `json:"model"`
			Stream   bool   `json:"stream"`
			Messages []struct {
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		text := "Hello there, all done."
		if n := len(body.Messages); n > 0 && bytes.Contains(body.Messages[n-1].Content, []byte("[SUGGESTION MODE")) {
			text = suggestion
		} else {
			s.mu.Lock()
			s.turns++
			s.mu.Unlock()
		}
		msg := standinMessage{
			ID: "msg_standin", Type: "message", Role: "assistant", Model: body.Model,
			Usage: standinUsage{InputTokens: 12, OutputTokens: 6},
		}
		if !body.Stream {
			done := "end_turn"
			msg.Content, msg.StopReason = []standinContent{{Type: "text", Text: text}}, &done
			_ = json.NewEncoder(w).Encode(msg)
			return
		}
		w.Header().Set("content-type", "text/event-stream")
		event := func(name string, data any) {
			b, _ := json.Marshal(data)
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, b)
		}
		done := "end_turn"
		event("message_start", struct {
			Type    string         `json:"type"`
			Message standinMessage `json:"message"`
		}{"message_start", msg})
		event("content_block_start", struct {
			Type         string         `json:"type"`
			Index        int            `json:"index"`
			ContentBlock standinContent `json:"content_block"`
		}{"content_block_start", 0, standinContent{Type: "text"}})
		event("content_block_delta", struct {
			Type  string         `json:"type"`
			Index int            `json:"index"`
			Delta standinContent `json:"delta"`
		}{"content_block_delta", 0, standinContent{Type: "text_delta", Text: text}})
		event("content_block_stop", struct {
			Type  string `json:"type"`
			Index int    `json:"index"`
		}{"content_block_stop", 0})
		msgDelta := struct {
			Type  string `json:"type"`
			Delta struct {
				StopReason   *string `json:"stop_reason"`
				StopSequence *string `json:"stop_sequence"`
			} `json:"delta"`
			Usage struct {
				OutputTokens int `json:"output_tokens"`
			} `json:"usage"`
		}{Type: "message_delta"}
		msgDelta.Delta.StopReason = &done
		msgDelta.Usage.OutputTokens = 6
		event("message_delta", msgDelta)
		event("message_stop", struct {
			Type string `json:"type"`
		}{"message_stop"})
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *ClaudeStandIn) TurnCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.turns
}
