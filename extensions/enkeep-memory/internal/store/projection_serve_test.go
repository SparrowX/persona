package store

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// TestServeProjectionLazyDropsHeavyLedgersAndRefreshesGraphHot verifies that on
// a real split store with LazyLedgers enabled, ReadServeProjection refreshes
// graphHot before clearing Graph, omits Items, and marks Proposals as slimmed.
func TestServeProjectionLazyDropsHeavyLedgersAndRefreshesGraphHot(t *testing.T) {
	dir := buildLazyTestSplitStore(t, nil)
	builtHot := 0
	st, err := OpenWithOptions(dir, OpenOptions{
		LazyEvidence: true,
		LazyLedgers:  true,
		BuildGraphHotIndex: func(s *State) *GraphHotIndex {
			builtHot++
			if s == nil || s.Graph == nil {
				return nil
			}
			return &GraphHotIndex{NodeCount: len(s.Graph.Nodes)}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	st.Lock()
	defer st.Unlock()
	if !st.LazyLedgersActive() {
		t.Fatal("expected LazyLedgersActive() == true on split store")
	}

	st.S.Graph = &Graph{
		Nodes:      map[string]*Node{"n-1": {ID: "n-1", Type: entry.ScopeProject, Name: "Synthetic"}},
		Assertions: map[string]*Assertion{},
	}
	st.S.graphHot = nil
	st.S.Items = map[string]*Item{"it-1": {ID: "it-1", Class: Fact, Claim: "Synthetic item"}}
	st.S.Proposals = []*Proposal{{
		ID: "p-1", Kind: "person_card", Status: "blocked", Title: "Synthetic",
		Change: json.RawMessage(`{"profile":{"summary":"heavy payload"}}`),
		Detail: "full detail",
	}}

	// Generic CoW projection still shares the heavy objects (existing contract).
	generic := st.ReadProjection(time.Now())
	if generic.Graph == nil || generic.Items == nil || len(generic.Proposals) == 0 || generic.ProposalsSlimmed() {
		t.Fatal("generic ReadProjection must preserve full CoW-sharing semantics")
	}

	serve := st.ReadServeProjection(time.Now())
	if serve.Graph != nil {
		t.Fatal("lazy serve projection carried the full Graph")
	}
	if serve.Items != nil {
		t.Fatal("lazy serve projection carried Items")
	}
	if !serve.ProposalsSlimmed() {
		t.Fatal("lazy serve projection must mark ProposalsSlimmed() == true")
	}
	if len(serve.Proposals) != 1 || serve.Proposals[0].ID != "p-1" || serve.Proposals[0].Status != "blocked" {
		t.Fatalf("lazy serve projection must keep a lightweight proposal summary, got %+v", serve.Proposals)
	}
	if len(serve.Proposals[0].Change) != 0 || serve.Proposals[0].Detail != "" {
		t.Fatal("proposal summary must not carry heavy change or detail payloads")
	}
	if serve.graphHot == nil || serve.graphHot.NodeCount != 1 || builtHot == 0 {
		t.Fatalf("graphHot not refreshed before clearing Graph: hot=%+v built=%d", serve.graphHot, builtHot)
	}
	if serve.readCache == nil {
		t.Fatal("shared read cache must be carried into the projection")
	}
}

// TestServeProjectionNonLazyKeepsFullState verifies non-lazy stores preserve
// the full Graph, Items, and unslimmed Proposals on ReadServeProjection.
func TestServeProjectionNonLazyKeepsFullState(t *testing.T) {
	st, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	st.Lock()
	defer st.Unlock()
	st.S.Graph = &Graph{
		Nodes:      map[string]*Node{"n-1": {ID: "n-1", Type: entry.ScopeProject, Name: "Synthetic"}},
		Assertions: map[string]*Assertion{},
	}
	st.S.Items = map[string]*Item{"it-1": {ID: "it-1", Class: Fact, Claim: "Synthetic item"}}
	st.S.Proposals = []*Proposal{{
		ID: "p-1", Kind: "person_card", Status: "pending", Title: "Synthetic",
		Change: json.RawMessage(`{"profile":{"summary":"full payload"}}`),
		Detail: "keep detail",
	}}

	serve := st.ReadServeProjection(time.Now())
	if serve.Graph == nil || len(serve.Graph.Nodes) != 1 {
		t.Fatal("non-lazy ReadServeProjection must keep full Graph")
	}
	if serve.Items == nil || serve.Items["it-1"] == nil {
		t.Fatal("non-lazy ReadServeProjection must keep Items")
	}
	if serve.ProposalsSlimmed() {
		t.Fatal("non-lazy ReadServeProjection must not set ProposalsSlimmed")
	}
	if len(serve.Proposals) != 1 || len(serve.Proposals[0].Change) == 0 || serve.Proposals[0].Detail != "keep detail" {
		t.Fatalf("non-lazy ReadServeProjection must keep full proposals, got %+v", serve.Proposals)
	}
}
