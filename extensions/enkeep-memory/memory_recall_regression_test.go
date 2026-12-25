package main

import (
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Evidence session classes must flow through the adapter so the Gate 3
// dispatched_task / meta_dev / scheduled blacklist actually rejects them.
func TestBuildIndexFromState_SessionClassBlacklist(t *testing.T) {
	for _, class := range []string{"dispatched_task", "meta_dev", "scheduled"} {
		st := &store.State{Entries: map[string]*entry.Entry{
			"wf-noise": {
				ID: "wf-noise", Facet: entry.Workflow, Status: entry.Stable,
				TaskType:   "incident_debug",
				Steps:      []string{"read facts", "locate cause"},
				ActiveDays: []string{"2026-12-10", "2026-12-12"}, Sessions: 2,
				Last:     "2026-12-20",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, SessionClass: entry.SessionClass(class)}},
			},
		}}
		idx := BuildRecallIndexFromState(st, nil, memsrc.RecallIndexOptions{
			FocusOnly: true, NowDay: "2026-12-24",
			WorkflowHardCap: 60, ToolHardCap: 40, FocusWorkflowCap: 20, FocusToolCap: 15,
		})
		if idx.Stats().WorkflowAdmitted != 0 {
			t.Fatalf("class %s must be rejected by Gate 3, admitted=%d reasons=%v",
				class, idx.Stats().WorkflowAdmitted, idx.Stats().WorkflowRejected)
		}
	}
}

// The MemoryClass fallback must prefer V06 and only use the legacy
// MemoryClass when V06 is empty.
func TestRecallSourceMemoryClassFallback(t *testing.T) {
	// V06 present wins.
	e1 := &entry.Entry{ID: "e1", MemoryClassV06: entry.ClassWorkflowPolicy, MemoryClass: entry.ClassPrinciple}
	s1 := recallSourceFromEntry(&store.State{}, e1)
	if s1.MemoryClass != string(entry.ClassWorkflowPolicy) {
		t.Fatalf("v06 must win, got %q", s1.MemoryClass)
	}
	// V06 empty -> legacy class used.
	e2 := &entry.Entry{ID: "e2", MemoryClassV06: "", MemoryClass: entry.ClassEnvProcedure}
	s2 := recallSourceFromEntry(&store.State{}, e2)
	if s2.MemoryClass != string(entry.ClassEnvProcedure) {
		t.Fatalf("legacy fallback must apply when v06 empty, got %q", s2.MemoryClass)
	}
}

// Session registry is TTL/LRU bounded rather than random eviction.
func TestRecallSessionRegistryLRUAndTTL(t *testing.T) {
	a := newApp()
	t.Cleanup(a.Close)
	a.recallSess = map[string]*recallSessionState{}
	a.recallMaxSessions = 3

	s1 := a.recallSessionFor("s1")
	s2 := a.recallSessionFor("s2")
	s3 := a.recallSessionFor("s3")
	// Touch s1 so it is newer than s2.
	s1.lastSeen = time.Now()
	s2.lastSeen = time.Now().Add(-time.Minute)
	// s4 creation evicts the oldest (s2), not a random key.
	a.recallSessionFor("s4")
	a.recallSessMu.Lock()
	_, hasS2 := a.recallSess["s2"]
	_, hasS1 := a.recallSess["s1"]
	_, hasS4 := a.recallSess["s4"]
	a.recallSessMu.Unlock()
	if hasS2 {
		t.Fatal("oldest session s2 should be LRU-evicted")
	}
	if !hasS1 || !hasS4 {
		t.Fatalf("recent sessions must remain: s1=%v s4=%v", hasS1, hasS4)
	}
	_ = s3
}

// Per-session cap bounds item ids and lineage markers together; an evicted
// lineage marker must not permanently block a later same-lineage item.
func TestRecallSessionInjectedCap(t *testing.T) {
	s := newRecallSessionState(time.Now())
	const n = recallMaxInjectedPerSession + 40
	items := make([]memsrc.RecallItem, n)
	for i := range items {
		items[i] = memsrc.RecallItem{
			ID:         "id-" + itoaRoot(i),
			Kind:       memsrc.RecallKindEntityFact,
			LineageKey: "lin-" + itoaRoot(i),
		}
	}
	s.commitLocked(items, memsrc.RecallTriggerTurnOpen)
	if len(s.injected) > recallMaxInjectedPerSession {
		t.Fatalf("injected map len %d exceeds strict cap %d", len(s.injected), recallMaxInjectedPerSession)
	}
	if len(s.order) != len(s.injected) {
		t.Fatalf("order %d != map %d (every key tracked)", len(s.order), len(s.injected))
	}
	if _, ok := s.injected["id-0"]; ok {
		t.Fatal("oldest item id should be evicted")
	}
	if _, ok := s.injected["lineage:lin-0"]; ok {
		t.Fatal("oldest lineage marker should be evicted too")
	}
}

func itoaRoot(i int) string {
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

// A persona MCP reference anywhere (including pitfall text) rejects the scope.
func TestDeriveToolScope_PersonaMCPRejected(t *testing.T) {
	e := &entry.Entry{
		ID: "p", Facet: entry.Tools,
		Object:  "mcp:persona:persona_tool_call",
		Pitfall: "host: some remote failure detail",
	}
	if got := deriveRecallToolScope(e); got != "" {
		t.Fatalf("persona MCP entry must yield empty scope, got %q", got)
	}
}

// Free-text pitfall must not synthesize a cli: scope in Pass 1.
func TestDeriveToolScope_FreeTextPitfallNotScoped(t *testing.T) {
	e := &entry.Entry{
		ID: "f", Facet: entry.Tools,
		Pitfall: "cli: something failed while running the command",
	}
	if got := deriveRecallToolScope(e); got != "" {
		t.Fatalf("free-text pitfall must not fabricate a scope, got %q", got)
	}
}

// Structured explicit scope still wins even when pitfall is noisy.
func TestDeriveToolScope_StructuredScopeWins(t *testing.T) {
	e := &entry.Entry{
		ID: "s", Facet: entry.Tools,
		Object:  "cli:git",
		Pitfall: "cli: something unrelated in prose",
	}
	if got := deriveRecallToolScope(e); got != "cli:git" {
		t.Fatalf("structured cli:git must be returned, got %q", got)
	}
}
