package tuisubmit

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTUIMessageText(t *testing.T) {
	dir := t.TempDir()
	text, err := MessageText([]map[string]any{
		{"type": "text", "text": "!rm -rf is not a command here"},
		{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": "aGk="}},
	}, dir, 1)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "image-1-1.png")
	if text != " !rm -rf is not a command here\n\n[Image attached: "+path+"]" {
		t.Fatalf("text %q", text)
	}
	if b, _ := os.ReadFile(path); string(b) != "hi" {
		t.Fatalf("image %q", b)
	}
}

// Compact writes /compact as a plain string or text block; non-user and malformed lines are refused.
func TestTUIUserContentTakesStringAndBlocks(t *testing.T) {
	for _, line := range []string{
		`{"type":"user","message":{"role":"user","content":"/compact"}}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"text","text":"/compact"}]}}`,
	} {
		content, ok := userContent([]byte(line))
		if !ok {
			t.Fatalf("%s: not a user message", line)
		}
		if text, err := MessageText(content, t.TempDir(), 1); err != nil || text != "/compact" {
			t.Fatalf("%s: typed %q %v", line, text, err)
		}
	}
	for _, line := range []string{`{"type":"control_request"}`, `{"type":"user","message":{"content":42}}`, `not json`} {
		if _, ok := userContent([]byte(line)); ok {
			t.Fatalf("%s taken as a user message", line)
		}
	}
}
