package assistant

import (
	"strings"
	"testing"

	execassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
)

func TestAssistantCardPreviewUsesFallback(t *testing.T) {
	got := execassistant.Snippet("Conclusion\n```persona-view\n{\"fallback\":\"Build complete\",\"sections\":[]}\n```\n")
	if strings.Contains(got, "sections") || strings.Contains(got, "persona-view") || !strings.Contains(got, "Build complete") {
		t.Fatalf("preview %q", got)
	}
}
