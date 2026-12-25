package memsrc

import (
	"runtime"
	"testing"
	"time"
)

// maxRecallSources builds a worst-case corpus across ALL six kinds that exceeds
// every hard cap, so the projection has to reject/truncate. It is used by both
// benchmarks and the retained-heap budget test.
func maxRecallSources() []RecallSource {
	var srcs []RecallSource
	// Workflow: 120 candidates (hard cap 60 / focus 20).
	for i := 0; i < 120; i++ {
		srcs = append(srcs, RecallSource{
			ID: "wf-" + itoaBench(i), Kind: RecallKindWorkflowCard, Facet: "workflow",
			TaskType: "incident_debug", TaskHint: "structured incident root cause walkthrough",
			Steps:        []string{"read only facts first", "locate the root cause", "apply minimal stopgap", "define durable boundary"},
			AntiPatterns: []string{"mutate before measuring"},
			ActiveDays:   []string{"2026-12-10", "2026-12-12", "2026-12-15"}, Sessions: 3,
			LastDay: "2026-12-20", SourceRef: "chat/2026-12-20",
			Entities: []string{"project:alpha", "host:db-1"},
		})
	}
	// Tool pitfalls: 80 (hard cap 40 / focus 15).
	for i := 0; i < 80; i++ {
		srcs = append(srcs, RecallSource{
			ID: "tp-" + itoaBench(i), Kind: RecallKindToolPitfall, Facet: "tools", ToolScope: "cli:git",
			ErrorSigs:  []string{"not_a_git_repository_or_any_parent"},
			Pitfall:    "running git from a subdirectory of a multi-repo checkout",
			Fix:        "pass -C <repo-root> explicitly instead of relying on cwd",
			ActiveDays: []string{"2026-12-11", "2026-12-18"}, Sessions: 2,
			LastDay: "2026-12-20", UserCorrected: i%3 == 0, Entities: []string{"cli:git"},
		})
	}
	// Stance tension: 40 (cap 12).
	for i := 0; i < 40; i++ {
		srcs = append(srcs, RecallSource{
			ID: "st-" + itoaBench(i), Kind: RecallKindStanceTension, Facet: "judgement",
			Text:      "a verified domain judgement about tradeoff and reversibility " + itoaBench(i),
			Confirmed: true, ActiveDays: []string{"2026-12-10", "2026-12-12"}, Sessions: 2, LastDay: "2026-12-19",
		})
	}
	// Scoped interaction rules: 40 (cap 12).
	for i := 0; i < 40; i++ {
		srcs = append(srcs, RecallSource{
			ID: "rs-" + itoaBench(i), Kind: RecallKindRuleScoped, Facet: "interaction",
			Text:      "project scoped collaboration guardrail for handoff and review " + itoaBench(i),
			Confirmed: true, ActiveDays: []string{"2026-12-11", "2026-12-13"}, Sessions: 2, LastDay: "2026-12-18",
		})
	}
	// Entity facts: 60 (cap 24).
	for i := 0; i < 60; i++ {
		srcs = append(srcs, RecallSource{
			ID: "ef-" + itoaBench(i), Kind: RecallKindEntityFact, Facet: "world",
			Text:      "durable project or device state relation and current value " + itoaBench(i),
			Confirmed: true, ActiveDays: []string{"2026-12-09", "2026-12-14"}, Sessions: 2, LastDay: "2026-12-17",
			Entities: []string{"project:alpha"},
		})
	}
	// Person profiles: 40 (cap 12).
	for i := 0; i < 40; i++ {
		srcs = append(srcs, RecallSource{
			ID: "pp-" + itoaBench(i), Kind: RecallKindPersonProfile, Facet: "people",
			Text:      "objective collaboration preference and focus dimension " + itoaBench(i),
			Confirmed: true, ActiveDays: []string{"2026-12-10", "2026-12-16"}, Sessions: 2, LastDay: "2026-12-16",
		})
	}
	return srcs
}

func itoaBench(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for i > 0 {
		b = append([]byte{byte('0' + i%10)}, b...)
		i /= 10
	}
	return string(b)
}

func BenchmarkBuildRecallIndex(b *testing.B) {
	srcs := maxRecallSources()
	opts := DefaultRecallIndexOptions()
	b.ReportAllocs()
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		idx := BuildRecallIndex(srcs, opts)
		if idx.Stats().WorkflowAdmitted == 0 {
			b.Fatal("empty index")
		}
	}
}

func BenchmarkSelectRecallRuleOnly(b *testing.B) {
	idx := BuildRecallIndex(maxRecallSources(), DefaultRecallIndexOptions())
	req := RecallRequest{Trigger: RecallTriggerTurnOpen, TaskType: "incident_debug", Query: "production incident debug root cause"}
	b.ReportAllocs()
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		resp := SelectRecall(req, idx, nil, time.Now())
		if len(resp.Items) == 0 {
			b.Fatal("no items")
		}
	}
}

func BenchmarkSelectRecallToolErrorO1(b *testing.B) {
	idx := BuildRecallIndex(maxRecallSources(), DefaultRecallIndexOptions())
	req := RecallRequest{Trigger: RecallTriggerToolError, ToolScopes: []string{"cli:git"}, ErrorSig: "not_a_git_repository_or_any_parent"}
	b.ReportAllocs()
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		_ = SelectRecall(req, idx, nil, time.Now())
	}
}

// TestRecallIndexHeapBudget verifies the bounded six-kind index retains well
// under the 200 KB hot-index heap budget. It measures the retained heap delta
// around a maximum-size build after a forced GC.
func TestRecallIndexHeapBudget(t *testing.T) {
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	idx := BuildRecallIndex(maxRecallSources(), DefaultRecallIndexOptions())
	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	delta := int64(after.HeapAlloc) - int64(before.HeapAlloc)
	if delta < 0 {
		delta = 0
	}
	if est := idx.Stats().EstimatedBytes; est >= 200*1024 {
		t.Fatalf("structural index estimate %d B >= 200 KB", est)
	}
	if delta > 200*1024 {
		t.Fatalf("retained heap delta %d B > 200 KB (estimate %d B, items %d)", delta, idx.Stats().EstimatedBytes, len(idx.ItemsView()))
	}
	t.Logf("wf=%d tool=%d other=%d estimate=%d B heap_delta=%d B items=%d",
		idx.Stats().WorkflowAdmitted, idx.Stats().ToolAdmitted, idx.Stats().OtherAdmitted,
		idx.Stats().EstimatedBytes, delta, len(idx.ItemsView()))
}
