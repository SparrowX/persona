package codexhome_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhome"
)

func TestAssistantRolloutIn(t *testing.T) {
	home := t.TempDir()
	sessionsFile := filepath.Join(home, "sessions", "2026", "12", "14", "rollout-test.jsonl")
	archivedFile := filepath.Join(home, "archived_sessions", "rollout-old.jsonl")
	otherFile := filepath.Join(home, "other", "rollout-test.jsonl")
	outsideFile := filepath.Join(t.TempDir(), "sessions", "rollout-test.jsonl")

	for _, p := range []string{sessionsFile, archivedFile, otherFile, outsideFile} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if !codexhome.AssistantRolloutIn(home, sessionsFile) {
		t.Fatalf("sessions rollout rejected: %s", sessionsFile)
	}
	if !codexhome.AssistantRolloutIn(home, archivedFile) {
		t.Fatalf("archived_sessions rollout rejected: %s", archivedFile)
	}
	if codexhome.AssistantRolloutIn(home, otherFile) {
		t.Fatalf("non-session subdir accepted: %s", otherFile)
	}
	if codexhome.AssistantRolloutIn(home, outsideFile) {
		t.Fatalf("outside path accepted: %s", outsideFile)
	}
	if codexhome.AssistantRolloutIn(home, "") {
		t.Fatal("empty path accepted")
	}
}
