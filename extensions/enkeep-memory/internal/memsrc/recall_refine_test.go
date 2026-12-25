package memsrc

import (
	"testing"
	"time"
)

func TestSanitizeRecallRefineRoute_ExcludesClaudeAndGPT(t *testing.T) {
	for _, bad := range []string{
		"gpt-4o", "openai/gpt-4", "GPT-5", "codex-mini", "azure-gpt",
		"claude-sonnet-5-5", "claude-opus-4", "anthropic/claude",
		"o1", "o3-mini", "o5", "", "   ",
	} {
		if _, ok := SanitizeRecallRefineRoute(bad); ok {
			t.Fatalf("route %q must be rejected by the recall refine guard", bad)
		}
	}
	for _, good := range []string{"gemini-2.5-flash", "gemini-2.0-flash", "local-flash-model"} {
		if _, ok := SanitizeRecallRefineRoute(good); !ok {
			t.Fatalf("route %q should be allowed", good)
		}
	}
}

type fakeRefiner struct {
	ids []string
}

func (f *fakeRefiner) RefineRecall(_ RecallRequest, _ []RecallItem) ([]string, error) {
	return f.ids, nil
}

func TestLaunchBackgroundRefine_DefaultOffAndNeverBlocks(t *testing.T) {
	store := NewPendingRefineStore()
	req := RecallRequest{SessionID: "s-bg"}
	cands := []RecallItem{{ID: "x", Kind: RecallKindWorkflowCard}}

	// Disabled by default: no launch.
	if LaunchBackgroundRefine(DefaultRecallRefineConfig(), &fakeRefiner{ids: []string{"x"}}, req, cands, store) {
		t.Fatal("default config must not launch a refiner")
	}
	// Forbidden route: no launch even when enabled.
	cfg := RecallRefineConfig{Enabled: true, Route: "claude-sonnet"}
	if LaunchBackgroundRefine(cfg, &fakeRefiner{ids: []string{"x"}}, req, cands, store) {
		t.Fatal("forbidden route must not launch")
	}
	// Allowed route launches and lands in the next-round store.
	cfg = RecallRefineConfig{Enabled: true, Route: "gemini-flash", BudgetMS: 100}
	if !LaunchBackgroundRefine(cfg, &fakeRefiner{ids: []string{"x"}}, req, cands, store) {
		t.Fatal("allowed route should launch")
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if ids, ok := store.Take("s-bg"); ok {
			if len(ids) != 1 || ids[0] != "x" {
				t.Fatalf("unexpected pending ids %v", ids)
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("background result never reached next-round store")
}

func TestPendingRefineStore_TTLAndBounded(t *testing.T) {
	s := NewPendingRefineStore()
	s.Store("a", []string{"1"})
	if _, ok := s.Take("a"); !ok {
		t.Fatal("expected pending value")
	}
	if _, ok := s.Take("a"); ok {
		t.Fatal("pending value must be consume-once")
	}
	for i := 0; i < s.maxSess+5; i++ {
		s.Store(string(rune('a'+i%26))+itoaBench(i), []string{"x"})
	}
	s.mu.Lock()
	n := len(s.vals)
	s.mu.Unlock()
	if n > s.maxSess {
		t.Fatalf("store exceeded bound: %d > %d", n, s.maxSess)
	}
}
