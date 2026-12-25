package sessionexec

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/chatsearch/searchtext"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestSearchItemsForHitsFindsMatchInTruncatedTextTail(t *testing.T) {
	// Exceeds transcript pageTextLen (24 KiB) so LoadedItems truncates user Text and sets FullSize > 0.
	longPrompt := strings.Repeat("filler words for prefix ", 1600) + "unique_tail_marker_9271"
	line := fmt.Sprintf(`{"type":"user","uuid":"u1","timestamp":"2026-11-10T10:00:01Z","message":{"role":"user","content":%q}}`+"\n", longPrompt)
	p := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(p, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	f := transcript.NewFile(p)
	if _, _, err := f.RefreshSpan(); err != nil {
		t.Fatal(err)
	}
	items, _ := f.LoadedItems()
	if len(items) != 1 || items[0].FullSize == 0 {
		t.Fatalf("expected 1 truncated item with FullSize > 0, got len=%d", len(items))
	}
	if strings.Contains(items[0].Text, "unique_tail_marker_9271") {
		t.Fatal("test setup failed: marker should lie past pageTextLen truncation cutoff")
	}

	hits, more, totalBytes := SearchItemsForHits(f, items, []string{"unique_tail_marker_9271"}, false, 3)
	if len(hits) != 1 || more != 0 || totalBytes != len(hits[0].Snippet) {
		t.Fatalf("got hits=%d more=%d totalBytes=%d, want 1 hit in truncated tail", len(hits), more, totalBytes)
	}
	if !strings.Contains(hits[0].Snippet, "unique_tail_marker_9271") {
		t.Fatalf("snippet %q does not contain tail marker", hits[0].Snippet)
	}
}

func TestSearchItemsForHitsFindsMatchInTruncatedToolResultTail(t *testing.T) {
	// Exceeds transcript pageOutputLen (4 KiB) so LoadedItems truncates tool_result Text and sets FullSize > 0.
	longOut := strings.Repeat("stdout line prefix\n", 350) + "tool_tail_needle_8312"
	content := fmt.Sprintf(`{"type":"assistant","uuid":"a1","timestamp":"2026-11-10T10:00:01Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"tu1","name":"Bash","input":{"command":"echo hi"}}]}}`+"\n"+
		`{"type":"user","uuid":"u1","parentUuid":"a1","timestamp":"2026-11-10T10:00:02Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tu1","content":%q}]}}`+"\n", longOut)
	p := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	f := transcript.NewFile(p)
	if _, _, err := f.RefreshSpan(); err != nil {
		t.Fatal(err)
	}
	items, _ := f.LoadedItems()
	var cutFound bool
	for _, it := range items {
		if it.Kind == proto.KindToolResult && it.FullSize > 0 && !strings.Contains(it.Text, "tool_tail_needle_8312") {
			cutFound = true
		}
	}
	if !cutFound {
		t.Fatalf("test setup failed: expected truncated tool_result without tail needle, got %+v", items)
	}

	if hits, _, _ := SearchItemsForHits(f, items, []string{"tool_tail_needle_8312"}, false, 3); len(hits) != 0 {
		t.Fatalf("includeTools=false returned %d hits, want 0", len(hits))
	}
	hits, more, totalBytes := SearchItemsForHits(f, items, []string{"tool_tail_needle_8312"}, true, 3)
	if len(hits) != 1 || more != 0 || totalBytes != len(hits[0].Snippet) {
		t.Fatalf("got hits=%d more=%d totalBytes=%d, want 1 tool_result tail hit", len(hits), more, totalBytes)
	}
	if hits[0].Role != "tool" || !strings.Contains(hits[0].Snippet, "tool_tail_needle_8312") {
		t.Fatalf("unexpected hit: %+v", hits[0])
	}
}

func TestSearchItemsForHitsMoreExcludesRedactedOnlyMatches(t *testing.T) {
	redactedText := "Authorization: Bearer secretneedle998877665544332211"
	sanitized, err := transcript.SanitizeShareText(redactedText)
	if err != nil {
		t.Fatalf("SanitizeShareText failed: %v", err)
	}
	if strings.Contains(strings.ToLower(sanitized), "secretneedle998877665544332211") {
		t.Fatalf("test setup failed: SanitizeShareText did not redact bearer token: %q", sanitized)
	}

	// Items are oldest-to-newest; SearchItemsForHits scans newest-first.
	items := []proto.Item{
		{ID: "older#0", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: redactedText},
		{ID: "newer#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "plain note mentioning secretneedle998877665544332211"},
	}
	hits, more, _ := SearchItemsForHits(nil, items, []string{"secretneedle998877665544332211"}, false, 1)
	if len(hits) != 1 {
		t.Fatalf("got %d hits, want 1", len(hits))
	}
	if more != 0 {
		t.Fatalf("more = %d, want 0 (redacted-only older item must not be counted)", more)
	}
}

func TestSearchItemsForHitsNilFileCutItemFailsClosed(t *testing.T) {
	items := []proto.Item{
		{ID: "cut#0", Seq: 1, Role: "assistant", Kind: proto.KindText, Text: "needle in cut copy", FullSize: 30000},
	}
	hits, more, totalBytes := SearchItemsForHits(nil, items, []string{"needle"}, false, 3)
	if len(hits) != 0 || more != 0 || totalBytes != 0 {
		t.Fatalf("got hits=%d more=%d totalBytes=%d, want 0 on nil transcript.File", len(hits), more, totalBytes)
	}
}

// searchHitFor must drop a hit whose matched word falls inside a span transcript.SanitizeShareText replaces: the
// search must never answer "this token is in session X" (docs/plans/plan-session-search.md "Privacy and
// redaction"). Each case is one secret shape share_sanitize.go redacts, with the query landing inside it.
func TestHitForDropsHitsInsideEverySecretShape(t *testing.T) {
	cases := []struct {
		name, text, query string
	}{
		{"sk- token", "use the key sk-abcdefghijklmnopqrstuvwxyz123456 to call it", "abcdefghijklmnopqrstuvwxyz123456"},
		{"github token", "token ghp_0123456789abcdefABCDEF0123 in the env", "0123456789abcdefABCDEF0123"},
		{"bearer header", "curl -H 'Authorization: Bearer abc.def.ghi' https://example.com", "abc.def.ghi"},
		{"private key block", "backup:\n-----BEGIN RSA PRIVATE KEY-----\nMIIBogIBAAJ...\n-----END RSA PRIVATE KEY-----\ndone", "miibogibaaj"},
		{"password assignment", `password="synthetic-password-value" sent to the server`, "synthetic-password-value"},
		{"env assignment", "DB_PASSWORD=8675309 was rotated", "8675309"},
		{"url credential", "fetch https://me:synthetic-password@example.test/?token=synthetic-token now", "synthetic-password"},
		{"slack token", "found slack xoxb-1234567890-synthetic-value in the log", "1234567890-synthetic-value"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			words := searchtext.Words(c.query)
			if len(words) == 0 {
				t.Fatalf("query %q folds to no words", c.query)
			}
			snippet, _, ok := searchHitFor(c.text, words)
			if ok {
				t.Fatalf("searchHitFor kept a hit inside a redacted %s: snippet=%q", c.name, snippet)
			}
		})
	}
}

// A query word elsewhere in the same item, away from any secret, still gets a hit, and the secret itself never
// appears in the snippet even though it is nowhere near the match: SanitizeShareText runs over the whole text
// before searchtext.Snippet ever cuts a window.
func TestHitForKeepsHitsAwayFromSecretsAndNeverShowsThem(t *testing.T) {
	text := "the login page fix is done. Authorization: Bearer abc.def.ghi was rotated afterwards"
	words := searchtext.Words("login page fix")
	snippet, ranges, ok := searchHitFor(text, words)
	if !ok {
		t.Fatalf("searchHitFor dropped a hit that never touches the secret")
	}
	if len(ranges) == 0 {
		t.Fatalf("searchHitFor returned no match ranges for %q", snippet)
	}
	if strings.Contains(snippet, "abc.def.ghi") {
		t.Fatalf("snippet still carries the bearer token: %q", snippet)
	}
}

// searchItemText is what sessions.search indexes from one item: the chat's own words by default
// (searchtext.IndexText), and with includeTools the tool name plus proto.RedactArgs's redaction of tool_input, or
// the tool's own output text. Without includeTools a tool item gives nothing to search at all.
func TestItemTextToolsOnlyWithIncludeTools(t *testing.T) {
	call := proto.Item{Kind: proto.KindToolUse, Role: "assistant", ToolName: "Bash", ToolInput: []byte(`{"command":"echo hi","api_key":"synthetic-tool-key"}`)}
	if _, _, ok := searchItemText(call, false); ok {
		t.Fatal("a tool_use item must give no searchable text without include_tools")
	}
	text, role, ok := searchItemText(call, true)
	if !ok || role != "tool" {
		t.Fatalf("searchItemText(includeTools=true) = (%q, %q, %v)", text, role, ok)
	}
	if strings.Contains(text, "synthetic-tool-key") {
		t.Fatalf("proto.RedactArgs did not redact the tool input before indexing: %q", text)
	}
	if !strings.Contains(text, "Bash") {
		t.Fatalf("searchItemText dropped the tool name: %q", text)
	}

	result := proto.Item{Kind: proto.KindToolResult, Role: "user", Text: "exit 0: wrote the retry budget fix"}
	if _, _, ok := searchItemText(result, false); ok {
		t.Fatal("a tool_result item must give no searchable text without include_tools")
	}
	text, role, ok = searchItemText(result, true)
	if !ok || role != "tool" || !strings.Contains(text, "retry budget fix") {
		t.Fatalf("searchItemText(tool_result, includeTools=true) = (%q, %q, %v)", text, role, ok)
	}
}

// Thinking and image items are never searchable, include_tools or not: sessions.search only ever looks at the
// user's and the assistant's own words, and (opt in) tool names, input and output.
func TestItemTextNeverIndexesThinkingOrImages(t *testing.T) {
	for _, it := range []proto.Item{
		{Kind: proto.KindThinking, Role: "assistant", Text: "the plan is to check RELAY_RETRY_BUDGET"},
		{Kind: proto.KindImage, Role: "user"},
	} {
		if _, _, ok := searchItemText(it, true); ok {
			t.Fatalf("searchItemText must never index kind %q", it.Kind)
		}
	}
}
