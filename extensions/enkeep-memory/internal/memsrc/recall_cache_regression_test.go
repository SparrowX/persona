package memsrc

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Catalog bucket ordering is deterministic: equal counts tie-break by name.
func TestCatalogBucketSortTieBreak(t *testing.T) {
	d := RecallCatalogData{
		WorkflowBuckets: []CatalogBucket{{Name: "zeta", Count: 2}, {Name: "alpha", Count: 2}, {Name: "mid", Count: 5}},
	}
	text := RenderRecallCatalog(d, Nucleus4KSeg4CatalogBytes)
	if text == "" {
		t.Fatal("empty catalog")
	}
	// "mid" (count 5) must precede the count-2 pair; alpha must precede zeta.
	mid := indexStr(text, "mid(5)")
	alpha := indexStr(text, "alpha(2)")
	zeta := indexStr(text, "zeta(2)")
	if !(mid < alpha && alpha < zeta) {
		t.Fatalf("order not count-desc/name-asc: mid=%d alpha=%d zeta=%d\n%s", mid, alpha, zeta, text)
	}
}

func indexStr(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// A lineage key bound to an item later merged by bigram dedup must map to the
// surviving index, not a stale pre-append index (which could panic/out-of-range).
func TestDedupLineageMappingAfterBigramMerge(t *testing.T) {
	items := []RecallItem{
		{ID: "i0", Kind: RecallKindEntityFact, Text: "alpha beta gamma delta epsilon", LineageKey: "L0"},
		{ID: "i1", Kind: RecallKindWorkflowCard, Text: "alpha beta gamma delta epsilon", LineageKey: "L1"},
		{ID: "i2", Kind: RecallKindRuleScoped, Text: "totally different wording about logistics", LineageKey: "L1"},
	}
	tr := &RecallTrace{RejectReasons: map[string]int{}}
	out := dedupRecallItems(items, tr) // must not panic
	if len(out) != 1 {
		t.Fatalf("want exactly one survivor, got %d: %+v", len(out), out)
	}
	if out[0].ID != "i1" {
		t.Fatalf("higher-priority workflow should survive as base, got %s", out[0].ID)
	}
}

// O(1) lookup must resolve a long observed error against a short stored
// signature (request-prefix direction), and domain filtering must not drop the
// only admissible candidate.
func TestLookupToolErrorBidirectionalPrefixAndDomain(t *testing.T) {
	idx := BuildRecallIndex([]RecallSource{
		{
			ID: "life-blocked", Kind: RecallKindToolPitfall, Facet: "tools", Domain: "life",
			ToolScope: "cli:git", ErrorSigs: []string{"not_a_git_repository"},
			Fix: "life anchor fix", Sessions: 2, LastDay: "2026-12-20",
		},
		{
			ID: "work-hit", Kind: RecallKindToolPitfall, Facet: "tools", Domain: "work",
			ToolScope: "cli:git", ErrorSigs: []string{"not_a_git_repository"},
			Fix: "use git -C root", Sessions: 2, LastDay: "2026-12-20", Confirmed: true,
		},
	}, recentOpts())

	// Long real error request against the short curated stored signature.
	cands := idx.LookupToolErrorCandidates("cli:git", "not_a_git_repository_in_a_nested_directory")
	if len(cands) == 0 {
		t.Fatal("bidirectional prefix lookup returned no candidates")
	}
	resp := SelectRecall(RecallRequest{
		Trigger: RecallTriggerToolError, Domain: "work",
		ToolScopes: []string{"cli:git"}, ErrorSig: "not_a_git_repository_in_a_nested_directory",
	}, idx, nil, time.Now())
	if len(resp.Items) != 1 || resp.Items[0].ID != "work-hit" {
		t.Fatalf("domain wall should filter the life candidate and keep work-hit, got %+v", resp.Items)
	}
}

// Stance catalog handles expand to stance_tension, never person_profile.
func TestCatalogHandleStanceExpansion(t *testing.T) {
	idx := BuildRecallIndex([]RecallSource{
		{ID: "st1", Kind: RecallKindStanceTension, Facet: "judgement", Text: "verified stance about reversibility", Confirmed: true, ActiveDays: []string{"a", "b"}},
		{ID: "pp1", Kind: RecallKindPersonProfile, Facet: "people", Text: "key person collaboration style", Confirmed: true, ActiveDays: []string{"a", "b"}},
	}, recentOpts())
	for _, handle := range []string{"stance", "verified-stance", "stance_tension"} {
		resp := SelectRecall(RecallRequest{Trigger: RecallTriggerMissRetry, CatalogHandle: handle}, idx, map[string]struct{}{}, time.Now())
		if len(resp.Items) != 1 || NormalizeRecallKind(resp.Items[0].Kind) != RecallKindStanceTension {
			t.Fatalf("handle %q should expand stance item, got %+v", handle, resp.Items)
		}
	}
	resp := SelectRecall(RecallRequest{Trigger: RecallTriggerMissRetry, CatalogHandle: "key-people"}, idx, map[string]struct{}{}, time.Now())
	if len(resp.Items) != 1 || NormalizeRecallKind(resp.Items[0].Kind) != RecallKindPersonProfile {
		t.Fatalf("key-people should expand person profile, got %+v", resp.Items)
	}
}

func TestTruncateBytesShortLimitValidUTF8(t *testing.T) {
	got := truncateBytes("\u65e5\u672c\u8a9e", 3)
	if got != "\u65e5" {
		t.Fatalf("max=3 CJK should keep one 3-byte rune, got %q", got)
	}
	if got := truncateBytes("\u65e5\u672c\u8a9e", 2); got != "" {
		t.Fatalf("max=2 cannot hold a 3-byte rune, want empty valid prefix, got %q", got)
	}
	for _, r := range []string{"\u65e5\u672c\u8a9e", "a\u00e9b", "x"} {
		out := truncateBytes(r, 2)
		if !validUTF8(out) {
			t.Fatalf("truncateBytes produced invalid UTF-8: %q", out)
		}
		if len(out) > 2 {
			t.Fatalf("output %q exceeds max 2", out)
		}
	}
}

func validUTF8(s string) bool {
	for _, r := range s {
		if r == 0xFFFD {
			return false
		}
	}
	return true
}

// Tool pitfalls inherit the shared session-class provenance blacklist.
func TestToolProjectRejectsSessionClasses(t *testing.T) {
	for _, class := range []string{"dispatched_task", "meta_dev", "scheduled"} {
		s := RecallSource{
			ID: "t-" + class, Kind: RecallKindToolPitfall, Facet: "tools",
			ToolScope: "cli:git", Fix: "use -C", Sessions: 2, LastDay: "2026-12-20",
			SessionClasses: []string{class},
		}
		if _, reason, ok := projectTool(s, recentOpts(), "2026-12-24"); ok {
			t.Fatalf("tool source with session class %s must be rejected", class)
		} else if reason != "noise_session_class" {
			t.Fatalf("class %s: reason=%q want noise_session_class", class, reason)
		}
	}
}

// Catalog fingerprint changes must force a new pool view; identical calls must
// hit the cached view pointer on the second read.
func TestPoolViewCacheKeyIncludesCatalog(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{
		"e1": {ID: "e1", Facet: entry.Workflow, Status: entry.Stable, TaskType: "incident_debug",
			Steps: []string{"a", "b"}, ActiveDays: []string{"2026-12-10", "2026-12-12"}, Sessions: 2},
	}}
	cat1 := &RecallCatalogData{WorkflowBuckets: []CatalogBucket{{Name: "incident-debug", Count: 2}}}
	cat2 := &RecallCatalogData{WorkflowBuckets: []CatalogBucket{{Name: "incident-debug", Count: 9}}}

	args := func(cat *RecallCatalogData) (*poolBase, *poolRoomView, error) {
		base, view, _, err := pagePoolViewCtx(context.Background(), st, nil, nil,
			Nucleus4KContentBudgetBytes, false, "2026-12-24", 0, false,
			StandingProfileNucleus4K, true, false, nil, nil, false, "", nil, true, nil, cat)
		return base, view, err
	}
	_, v1, err := args(cat1)
	if err != nil {
		t.Fatal(err)
	}
	_, v1again, err := args(cat1)
	if err != nil {
		t.Fatal(err)
	}
	if v1 != v1again {
		t.Fatal("identical catalog should return the cached room view")
	}
	_, v2, err := args(cat2)
	if err != nil {
		t.Fatal(err)
	}
	if v2 == v1 {
		t.Fatal("changed catalog fingerprint must rebuild a distinct view")
	}
}
