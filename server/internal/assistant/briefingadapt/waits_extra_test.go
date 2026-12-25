package briefingadapt

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/modapi"
)

func TestDirectionIDsAndKeepBriefDirection(t *testing.T) {
	ids, idx := DirectionIDs("main", []string{"lead-1", "space-1"}, "lead-1", "pin-1", "active-1", "main", "")
	want := []string{"main", "lead-1", "space-1", "pin-1", "active-1"}
	if !slices.Equal(ids, want) {
		t.Fatalf("DirectionIDs = %v, want %v", ids, want)
	}
	for i, id := range want {
		if idx[id] != i {
			t.Fatalf("index[%s] = %d, want %d", id, idx[id], i)
		}
	}

	if !KeepBriefDirection(modapi.BriefDirection{ID: "main", Owner: true}, false) {
		t.Fatal("main direction must always be kept")
	}
	if !KeepBriefDirection(modapi.BriefDirection{ID: "lead-1"}, true) {
		t.Fatal("explicit supervisor must always be kept")
	}
	if KeepBriefDirection(modapi.BriefDirection{ID: "pin-quiet"}, false) {
		t.Fatal("empty extra pinned conversation with no open tasks or waits must be omitted from briefing")
	}
	if !KeepBriefDirection(modapi.BriefDirection{ID: "pin-active", Open: 1}, false) {
		t.Fatal("extra conversation with open task must be kept")
	}
	if !KeepBriefDirection(modapi.BriefDirection{ID: "pin-wait", Waits: []modapi.BriefWait{{Kind: "question"}}}, false) {
		t.Fatal("extra conversation with pending wait must be kept")
	}
	if !KeepBriefDirection(modapi.BriefDirection{ID: "pin-more", More: 2}, false) {
		t.Fatal("extra conversation with folded waits must be kept")
	}
}
