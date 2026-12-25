package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func seedRecallState(t *testing.T, dir string) (*store.Store, *curate.Curator) {
	t.Helper()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	state := &store.State{Entries: map[string]*entry.Entry{
		"wf-incident-1": {
			ID: "wf-incident-1", Facet: entry.Workflow, Status: entry.Stable,
			TaskType: "incident_debug", TaskHint: "production incident", WorkflowKind: "action_flow",
			Steps:        []string{"read only facts first", "locate the root cause", "apply a minimal stopgap"},
			AntiPatterns: []string{"change before measuring"},
			ActiveDays:   []string{"2026-12-10", "2026-12-12"}, Sessions: 2, Count: 2,
			Last: "2026-12-20", Updated: "2026-12-20T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		},
		"tp-git-1": {
			ID: "tp-git-1", Facet: entry.Tools, Status: entry.Stable,
			Object: "cli:git", Pitfall: "not a git repository in a nested directory",
			Fix:        "run git with -C pointing at the repository root",
			ActiveDays: []string{"2026-12-11", "2026-12-18"}, Sessions: 2, Count: 2,
			Last: "2026-12-19", Updated: "2026-12-19T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-11"}},
		},
	}}
	st.Replace(state)
	if err := st.Save(); err != nil {
		t.Fatal(err)
	}
	c := &curate.Curator{St: st, Cfg: curate.Defaults(), Loc: time.UTC, Live: &curate.Live{}, Now: func() time.Time { return time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC) }}
	c.Publish()
	return st, c
}

func TestMemoryRPC_RecallTurnOpenEndToEnd(t *testing.T) {
	dir := t.TempDir()
	_, c := seedRecallState(t, dir)
	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c

	raw, _ := json.Marshal(memsrc.RecallRequest{
		Contribution: memorySourceID, SessionID: "sess-recall-1", Trigger: "turn_open",
		Domain: "work", TaskType: "incident_debug", Query: "production incident debug",
	})
	out, err := a.memory(context.Background(), "recall", raw)
	if err != nil {
		t.Fatalf("memory.recall error: %v", err)
	}
	resp, ok := out.(*memsrc.RecallResponse)
	if !ok {
		t.Fatalf("unexpected type %T", out)
	}
	if len(resp.Items) == 0 {
		t.Fatal("expected at least one workflow card from seeded synthetic state")
	}
	var foundWF bool
	for _, it := range resp.Items {
		if it.Kind == memsrc.RecallKindWorkflowCard && it.ID == "wf-incident-1" {
			foundWF = true
		}
		if it.Kind == "" {
			t.Fatal("every item needs a canonical kind")
		}
	}
	if !foundWF {
		t.Fatalf("seeded workflow card not selected: %+v", resp.Items)
	}
	if resp.TotalBytes > memsrc.RecallDefaultTotalBytes {
		t.Fatalf("total bytes %d over cap", resp.TotalBytes)
	}

	// Unknown contribution is rejected.
	bad, _ := json.Marshal(memsrc.RecallRequest{Contribution: "other", Trigger: "turn_open"})
	if _, err := a.memory(context.Background(), "recall", bad); err == nil {
		t.Fatal("expected no-contribution error")
	}
	// Bad trigger rejected.
	badTrig, _ := json.Marshal(memsrc.RecallRequest{Contribution: memorySourceID, Trigger: "nope"})
	if _, err := a.memory(context.Background(), "recall", badTrig); err == nil {
		t.Fatal("expected invalid trigger error")
	}
}

func TestMemoryRPC_RecallToolErrorAndAntiRepeat(t *testing.T) {
	dir := t.TempDir()
	_, c := seedRecallState(t, dir)
	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c

	call := func() *memsrc.RecallResponse {
		raw, _ := json.Marshal(memsrc.RecallRequest{
			Contribution: memorySourceID, SessionID: "sess-tool-1", Trigger: "tool_error",
			ToolScopes: []string{"cli:git"}, ErrorSig: "not_a_git_repository",
		})
		out, err := a.memory(context.Background(), "recall", raw)
		if err != nil {
			t.Fatalf("recall: %v", err)
		}
		return out.(*memsrc.RecallResponse)
	}
	first := call()
	if len(first.Items) != 1 || first.Items[0].ID != "tp-git-1" {
		t.Fatalf("first tool_error should return the precise pitfall, got %+v", first.Items)
	}
	// Second identical call in the same session is suppressed by anti-repeat.
	second := call()
	if len(second.Items) != 0 {
		t.Fatalf("repeat tool_error must be suppressed, got %+v", second.Items)
	}
}

func TestMemoryRPC_RecallMissRetryWritesContentFreeFeedback(t *testing.T) {
	dir := t.TempDir()
	_, c := seedRecallState(t, dir)
	a := newApp()
	t.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c

	raw, _ := json.Marshal(memsrc.RecallRequest{
		Contribution: memorySourceID, SessionID: "sess-miss-1", Trigger: "miss_retry",
		CatalogHandle: "incident-debug",
	})
	out, err := a.memory(context.Background(), "recall", raw)
	if err != nil {
		t.Fatalf("miss_retry: %v", err)
	}
	resp := out.(*memsrc.RecallResponse)
	// The catalog handle must expand to the real seeded incident_debug card,
	// not just produce a feedback event.
	if len(resp.Items) == 0 {
		t.Fatalf("catalog handle incident-debug must expand to the seeded card, got none (warnings=%v)", resp.Warnings)
	}
	var found bool
	for _, it := range resp.Items {
		if it.ID == "wf-incident-1" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected wf-incident-1 from handle expansion, got %+v", resp.Items)
	}
	if resp.Feedback == nil || resp.Feedback.SessionHash == "" {
		t.Fatal("expected content-free feedback record")
	}
	if resp.Feedback.MissedItemID != "incident-debug" {
		t.Fatalf("unexpected feedback hint %q", resp.Feedback.MissedItemID)
	}
	data, err := os.ReadFile(filepath.Join(dir, "recall-feedback.jsonl"))
	if err != nil {
		t.Fatalf("feedback log not written: %v", err)
	}
	if len(data) == 0 || containsChineseOrSecret(string(data)) {
		t.Fatalf("feedback log empty or leaked content: %q", data)
	}
}

func containsChineseOrSecret(s string) bool {
	for _, r := range s {
		if r >= 0x4e00 && r <= 0x9fff {
			return true
		}
	}
	lower := strings.ToLower(s)
	for _, marker := range []string{"password=", "api_key=", "token="} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}
