package codexhistory_test

import (
	"errors"
	"os"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
)

func TestKeepExistingRollout(t *testing.T) {
	path := "/home/u/.codex/sessions/rollout.jsonl"

	got := codexhistory.KeepExistingRollout(path, func(p string) (string, error) {
		return "/resolved/" + p, nil
	})
	if want := "/resolved/" + path; got != want {
		t.Fatalf("resolved = %q, want %q", got, want)
	}

	got = codexhistory.KeepExistingRollout(path, func(string) (string, error) {
		return "", os.ErrNotExist
	})
	if got != "" {
		t.Fatalf("gone rollout = %q, want empty", got)
	}

	want := errors.New("permission denied")
	got = codexhistory.KeepExistingRollout(path, func(string) (string, error) {
		return "", want
	})
	if got != path {
		t.Fatalf("transient resolver error kept path = %q, want %q", got, path)
	}

	if got := codexhistory.KeepExistingRollout("", func(string) (string, error) {
		t.Fatal("resolver must not run for an empty path")
		return "", nil
	}); got != "" {
		t.Fatalf("empty path = %q", got)
	}
}
