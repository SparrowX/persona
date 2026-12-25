package tuisubmit

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestTUISyntheticPlaceholderDoesNotSettleAnAnswer(t *testing.T) {
	tr := NewTranslator()
	tr.Row([]byte(`{"type":"user","message":{"content":"hello"}}`))
	if ev := tr.Row([]byte(`{"type":"assistant","message":{"id":"s","model":"<synthetic>","content":[{"type":"text","text":"No response requested."}]}}`)); len(ev) != 0 {
		t.Fatalf("a synthetic reply reached the assistant stream: %v", ev)
	}
	events := tr.Row([]byte(`{"type":"system","subtype":"turn_duration"}`))
	if len(events) != 1 || events[0]["result"] != "" {
		t.Fatalf("expected an empty turn for the missing-reply recovery: %v", events)
	}
}

func TestTUITranslatorReadsATranscriptAsStreamJSON(t *testing.T) {
	rows := []string{
		`{"type":"permission-mode"}`, `{"type":"user","version":"2.1.325","message":{"role":"user","content":"<persona-context>x</persona-context>\n\nhi"}}`,
		`{"type":"assistant","version":"2.1.325","message":{"id":"m1","model":"claude-haiku","content":[{"type":"thinking","thinking":""}],"usage":{"input_tokens":2,"cache_read_input_tokens":100,"cache_creation_input_tokens":5}}}`, `{"type":"assistant","message":{"id":"m1","content":[{"type":"text","text":"Hello"}]}}`, `{"type":"assistant","isSidechain":true,"message":{"id":"s1","content":[{"type":"text","text":"sub"}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result","content":"ok"}]}}`, `{"type":"system","subtype":"turn_duration","durationMs":10}`, `{"type":"system","subtype":"turn_duration","durationMs":10}`,
		`{"type":"user","message":{"content":"<task-notification>done</task-notification>"}}`, `{"type":"assistant","isApiErrorMessage":true,"message":{"id":"m2","content":[{"type":"text","text":"API Error: 429"}]}}`, `{"type":"system","subtype":"turn_duration"}`,
		`{"type":"user","message":{"content":"again"}}`, `{"type":"system","subtype":"compact_boundary","compactMetadata":{"postTokens":1234}}`, `{"type":"user","message":{"content":[{"type":"text","text":"[Request interrupted by user]"}]}}`,
	}
	tr := NewTranslator()
	var got []string
	for _, r := range rows {
		for _, ev := range tr.Row([]byte(r)) {
			b, _ := json.Marshal(ev)
			got = append(got, string(b))
		}
	}
	want := []string{
		`{"claude_code_version":"2.1.325","subtype":"init","type":"system"}`,
		`{"event":{"message":{"model":"claude-haiku","usage":{"cache_creation_input_tokens":5,"cache_read_input_tokens":100,"input_tokens":2}},"type":"message_start"},"type":"stream_event"}`,
		`{"event":{"delta":{"text":"Hello","type":"text_delta"},"type":"content_block_delta"},"type":"stream_event"}`, `{"event":{"type":"message_stop"},"type":"stream_event"}`,
		`{"is_error":false,"result":"Hello","subtype":"success","type":"result"}`, `{"claude_code_version":"2.1.325","subtype":"init","type":"system"}`,
		`{"event":{"message":{"model":"","usage":{"cache_creation_input_tokens":0,"cache_read_input_tokens":0,"input_tokens":0}},"type":"message_start"},"type":"stream_event"}`,
		`{"event":{"delta":{"text":"API Error: 429","type":"text_delta"},"type":"content_block_delta"},"type":"stream_event"}`, `{"event":{"type":"message_stop"},"type":"stream_event"}`,
		`{"is_error":true,"result":"API Error: 429","subtype":"error_during_execution","type":"result"}`, `{"claude_code_version":"2.1.325","subtype":"init","type":"system"}`,
		`{"compact_metadata":{"post_tokens":1234},"subtype":"compact_boundary","type":"system"}`, `{"is_error":false,"result":"Request interrupted by user","subtype":"success","type":"result"}`,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if ev := tr.Idle(); ev != nil {
		t.Fatalf("an idle screen after the turn ended ended it again: %v", ev)
	}
}

func TestTUIIdleWaitsForMainThreadAPIRequest(t *testing.T) {
	tr := NewTranslator()
	feed := func(rows ...string) []map[string]any {
		var out []map[string]any
		for _, s := range rows {
			out = append(out, tr.Row([]byte(s))...)
		}
		return out
	}
	idle := func(want int) {
		t.Helper()
		if ev := tr.Idle(); len(ev) != want {
			t.Fatalf("idle events %v, want %d", ev, want)
		}
	}
	feed(`{"type":"api-request","timestamp":"2026-12-15T00:00:00Z","querySource":"repl_main_thread"}`,
		`{"type":"user","message":{"content":"hi"}}`)
	idle(0) // the first request can be written before its user row
	feed(`{"type":"api-request","timestamp":"2026-12-15T00:00:02Z","querySource":"repl_main_thread"}`)
	idle(0)
	feed(`{"type":"assistant","timestamp":"2026-12-15T00:00:01Z","message":{"id":"a","content":[{"type":"text","text":"old"}]}}`)
	idle(0) // request B still waits behind request A's older answer
	out := feed(`{"type":"assistant","timestamp":"2026-12-15T00:00:03Z","message":{"id":"b","content":[{"type":"text","text":"answer"}]}}`,
		`{"type":"system","subtype":"turn_duration"}`)
	if last := out[len(out)-1]; last["type"] != "result" || last["result"] != "answer" {
		t.Fatalf("the real answer did not settle: %v", out)
	}
	feed(`{"type":"user","message":{"content":"empty"}}`, `{"type":"api-request","querySource":"repl_main_thread"}`)
	idle(0)
	if out = feed(`{"type":"system","subtype":"turn_duration"}`); out[0]["result"] != "" {
		t.Fatalf("a real empty turn did not settle: %v", out)
	}
	feed(`{"type":"user","message":{"content":"/compact"}}`, `{"type":"api-request","querySource":"sdk"}`)
	idle(1) // local commands still settle, and background requests do not block them
	feed(`{"type":"api-request","querySource":"repl_main_thread"}`, `{"type":"user","message":{"content":"stale"}}`)
	idle(0)
	feed(`{"type":"user","isMeta":true,"message":{"content":"<command-name>/compact</command-name>"}}`,
		`{"type":"user","message":{"content":"/compact"}}`)
	idle(1) // a later local command is not wedged by the previous turn's stale request
	feed(`{"type":"api-request","timestamp":"2026-12-15T00:00:06Z","querySource":"repl_main_thread"}`,
		`{"type":"user","timestamp":"2026-12-15T00:00:05Z","message":{"content":"<command-name>/review</command-name>"}}`)
	idle(0) // the command's own newer request is not stale
}
