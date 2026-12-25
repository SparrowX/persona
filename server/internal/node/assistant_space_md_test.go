//go:build !node_shard || node_assistant

package node

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/spacedoc/spacedocadapt"
)

// Root wiring check for assistant.space_md: method table registration and (*Node).assistantSpaceMD delegation into
// node/assistant.SpaceMDCall. The full SPACE.md edit/history/symlink suite lives in internal/node/assistant/space_md_test.go.
func TestAssistantSpaceMDRPCBinding(t *testing.T) {
	if nodeBindings[assistantwire.DeviceAssistantSpaceMD] == nil {
		t.Error("assistant.space_md is not in the method table")
	}
	n, home := testNode(t)
	relDir := filepath.Join(".persona", "tracks", "qa-plain")
	dir := filepath.Join(home, relDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	initial := "# QA plain\n"
	if _, err := nodeassistant.PrepareSpaceDir(dir, nodeassistant.SpacePrepare{Slug: "qa-plain", InitialSpaceMD: initial}); err != nil {
		t.Fatal(err)
	}
	got, err := n.assistantSpaceMD(context.Background(), assistantwire.SpaceMDCall{
		Dir:  relDir,
		Slug: "qa-plain",
		Op:   assistantwire.SpaceMDGet,
	})
	if err != nil || got.Content != initial || got.Digest != spacedocadapt.Read(initial).Digest || got.Refused != "" {
		t.Fatalf("assistantSpaceMD get = %+v, %v", got, err)
	}
	if _, err := n.assistantSpaceMD(context.Background(), assistantwire.SpaceMDCall{
		Dir:  "../escape",
		Slug: "qa-plain",
		Op:   assistantwire.SpaceMDGet,
	}); err == nil {
		t.Error("parent traversal dir: accepted")
	}
}
