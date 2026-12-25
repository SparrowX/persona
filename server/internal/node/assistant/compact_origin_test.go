package assistant

import (
	"encoding/json"
	"testing"

	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestFindCompactBoundaryAndReconcileClaude(t *testing.T) {
	// Build a multi-page stream (>2000 items) so pagination in FindCompactBoundary is exercised.
	items := make([]proto.Item, 0, 2005)
	items = append(items, proto.Item{ID: "before", Seq: 1, Compact: &proto.Compact{Trigger: "manual", PreTokens: 180902}})
	for seq := 2; seq <= 2002; seq++ {
		items = append(items, proto.Item{ID: "msg", Seq: seq, Role: "user", Text: "hello"})
	}
	items = append(items,
		proto.Item{ID: "requested", Seq: 2003, Compact: &proto.Compact{Trigger: "manual", PreTokens: 180902}},
		proto.Item{ID: "later-manual", Seq: 2004, Compact: &proto.Compact{Trigger: "manual", PreTokens: 180902}},
	)
	fetch := func(after, limit int) ([]proto.Item, bool) {
		var page []proto.Item
		for _, it := range items {
			if it.Seq <= after {
				continue
			}
			page = append(page, it)
			if len(page) == limit {
				return page, true
			}
		}
		return page, false
	}

	records := []sessionassistant.AutomaticCompact{sessionassistant.NewAutomaticCompact(1, "hist-1")}
	if !sessionassistant.PendingAutomaticCompacts(records) {
		t.Fatal("expected pending automatic compact")
	}

	// Wrong history must not bind.
	unchanged, changed := ReconcileAutomaticCompacts(records, "hist-other", fetch)
	if changed || len(unchanged) != 1 || unchanged[0].Boundary != "" {
		t.Fatalf("wrong history bound record: changed=%v records=%+v", changed, unchanged)
	}

	// Matching history scans across pages and binds the first boundary after AfterSeq.
	bound, changed := ReconcileAutomaticCompacts(records, "hist-1", fetch)
	if !changed || len(bound) != 1 || bound[0].Boundary != "requested" {
		t.Fatalf("reconciled=%+v changed=%v, want boundary requested", bound, changed)
	}
	if sessionassistant.PendingAutomaticCompacts(bound) {
		t.Fatal("bound record still reported pending")
	}

	// Tagging projects Trigger="auto" only onto the bound boundary without mutating the source slice.
	boundaries := []proto.Item{items[0], items[len(items)-2], items[len(items)-1]}
	tagged := sessionassistant.TagAutomaticCompactItems(boundaries, bound, "hist-1")
	if tagged[0].Compact.Trigger != "manual" || tagged[1].Compact.Trigger != "auto" || tagged[1].Compact.PreTokens != 180902 || tagged[2].Compact.Trigger != "manual" {
		t.Fatalf("tagged boundaries = %+v, %+v, %+v", tagged[0].Compact, tagged[1].Compact, tagged[2].Compact)
	}
	if boundaries[1].Compact.Trigger != "manual" {
		t.Fatal("tagging mutated input slice")
	}
	// Replacement history does not inherit attribution; single-item read retains exact binding.
	if repl := sessionassistant.TagAutomaticCompactItems(boundaries[1:2], bound, "hist-replacement"); repl[0].Compact.Trigger != "manual" {
		t.Fatal("replacement history inherited automatic attribution")
	}
	if single := sessionassistant.TagAutomaticCompactItems(boundaries[1:2], bound, "hist-1"); single[0].Compact.Trigger != "auto" {
		t.Fatal("single-item historical read lost automatic attribution")
	}

	// Dropping pending records after failure ensures a later manual boundary is never claimed.
	dropped := sessionassistant.DropPendingAutomaticCompacts(records)
	if len(dropped) != 0 {
		t.Fatalf("failed pending record retained: %+v", dropped)
	}
}

func TestFindCompactBoundaryAndReconcileCodex(t *testing.T) {
	items := []proto.Item{
		{ID: "before", Seq: 1, Role: "system", Kind: proto.KindNotice, Text: transcript.CompactedNotice},
		// A user message quoting the canonical notice text must never be treated as a boundary.
		{ID: "quoted", Seq: 2, Role: "user", Kind: proto.KindText, Text: transcript.CompactedNotice},
		{ID: "requested", Seq: 3, Role: "system", Kind: proto.KindNotice, Text: transcript.CompactedNotice},
		{ID: "later-manual", Seq: 4, Role: "system", Kind: proto.KindNotice, Text: transcript.CompactedNotice},
	}
	fetch := func(after, limit int) ([]proto.Item, bool) {
		var page []proto.Item
		for _, it := range items {
			if it.Seq > after && len(page) < limit {
				page = append(page, it)
			}
		}
		return page, false
	}

	records := []sessionassistant.AutomaticCompact{sessionassistant.NewAutomaticCompact(1, "rollout-1")}
	bound, changed := ReconcileAutomaticCompacts(records, "rollout-1", fetch)
	if !changed || len(bound) != 1 || bound[0].Boundary != "requested" {
		t.Fatalf("Codex reconcile = %+v changed=%v, want requested", bound, changed)
	}

	// JSON round-trip preserves exact attribution.
	raw, err := json.Marshal(bound)
	if err != nil {
		t.Fatal(err)
	}
	var restored []sessionassistant.AutomaticCompact
	if err := json.Unmarshal(raw, &restored); err != nil {
		t.Fatal(err)
	}

	tagged := sessionassistant.TagAutomaticCompactItems(items, restored, "rollout-1")
	for i, it := range tagged {
		if i == 2 {
			if it.Compact == nil || it.Compact.Trigger != "auto" {
				t.Fatalf("Codex automatic boundary lost origin: %+v", it.Compact)
			}
		} else if it.Compact != nil {
			t.Fatalf("non-auto item %d gained origin: %+v", i, it.Compact)
		}
	}
	if items[2].Compact != nil {
		t.Fatal("projection mutated untyped Codex item slice")
	}
}
