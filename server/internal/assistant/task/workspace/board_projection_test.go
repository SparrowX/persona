package workspace

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The whole board of GET /api/v1/todos, on rows whose sections are the ones the root files such views under
// (TestTodosV2BoardProjectionSeparatesStatusFromAttention there).

const (
	needsYou      = assistantwire.TodoBoardSectionKeyNeedsYou
	inProgress    = assistantwire.TodoBoardSectionKeyInProgress
	pendingReview = assistantwire.TodoBoardSectionKeyPendingReview
	waiting       = assistantwire.TodoBoardSectionKeyWaiting
	plainTodo     = assistantwire.TodoBoardSectionKeyTodo
	someday       = assistantwire.TodoBoardSectionKeySomeday
	done          = assistantwire.TodoBoardSectionKeyDone
)

// boardRow is a listed task in section, its view ranked rank, created age before noon.
func boardRow(id, partOf string, section assistantwire.TodoBoardSectionKey, rank int, age time.Duration) *fakeRow {
	view := map[assistantwire.TodoBoardSectionKey]assistantwire.TodoSummary{
		needsYou:      {Phase: assistantwire.TodoPhaseNeedsYou, Section: assistantwire.TodoListSectionNeedsYou},
		inProgress:    {Phase: assistantwire.TodoPhaseWorking, Section: assistantwire.TodoListSectionWorking},
		pendingReview: {Phase: assistantwire.TodoPhaseWorking, Section: assistantwire.TodoListSectionWorking},
		waiting:       {Phase: assistantwire.TodoPhaseWaiting, Section: assistantwire.TodoListSectionWaiting},
		plainTodo:     {Phase: assistantwire.TodoPhaseTodo, Section: assistantwire.TodoListSectionTodo},
		someday:       {Phase: assistantwire.TodoPhaseSomeday, Section: assistantwire.TodoListSectionSomeday},
		done:          {Phase: assistantwire.TodoPhaseDone, Section: assistantwire.TodoListSectionDone},
	}[section]
	view.Rank = rank
	row := &fakeRow{id: id, partOf: partOf, section: section, view: &view, itemType: db.ItemTypeTask, carriable: true,
		createdAt: time.Date(2026, 11, 25, 12, 0, 0, 0, time.UTC).Add(-age)}
	if section == done {
		row.subOrder = 1 // closed longer than just now
	}
	return row
}

// projectBoard projects in as the list read does: effective directions first, then the board on the list's counts.
func projectBoard(in []*fakeRow, directions map[string]string) *assistantwire.TodoBoardProjection {
	directed := make([]DirectionRow, len(in))
	facts := make([]projection.Facts, len(in))
	views := make([]assistantwire.TodoSummary, len(in))
	for i, r := range in {
		directed[i], views[i] = r, *r.view
		facts[i] = projection.Facts{ID: r.id, PartOf: r.partOf, Quiet: r.quiet}
	}
	effective := EffectiveDirections(directed, directions)
	for _, r := range in {
		r.direction, r.directionName = effective[r.id], directions[effective[r.id]]
	}
	counts := projection.Counts(facts, views)
	return Project(rows(in...), directions, true, false, &counts)
}

func entryIDs(g assistantwire.TodoBoardStatusGroup) []wireids.TodoID {
	out := []wireids.TodoID{}
	for _, e := range g.Entries {
		out = append(out, e.TodoID)
	}
	return out
}

func TestBoardProjectionEmpty(t *testing.T) {
	got := projectBoard(nil, nil)
	if got == nil || len(got.StatusGroups) != len(assistantwire.TodoBoardSectionKeys) {
		t.Fatalf("empty board = %+v, want every status group", got)
	}
	for i, want := range assistantwire.TodoBoardSectionKeys {
		if g := got.StatusGroups[i]; g.Key != want || g.TotalCount != 0 || g.VisibleCount != 0 || g.Entries == nil || len(g.Entries) != 0 {
			t.Fatalf("status_groups[%d] = %+v, want the empty non-nil %s group", i, g, want)
		}
	}
	if got.DirectionGroups == nil || len(got.DirectionGroups) != 0 || got.SidebarTree == nil || len(got.SidebarTree) != 0 {
		t.Fatalf("direction_groups = %#v, sidebar_tree = %#v, want empty non-nil slices", got.DirectionGroups, got.SidebarTree)
	}
	if got.Counts != (assistantwire.TodoBoardCounts{}) {
		t.Fatalf("counts = %+v, want zero counts", got.Counts)
	}
}

func TestBoardProjectionStatusGroupsAndGoalFolding(t *testing.T) {
	in := []*fakeRow{
		// A goal in progress with folded and surfaced steps, one of them a step's own step.
		boardRow("goal_1", "", inProgress, 0, 10*time.Minute),
		boardRow("child_work", "goal_1", inProgress, 1, 9*time.Minute),
		boardRow("grandchild_wait", "child_work", waiting, 0, 8*time.Minute),
		boardRow("child_done", "goal_1", done, 0, 11*time.Minute),
		boardRow("child_blocked", "goal_1", needsYou, 1, 7*time.Minute),
		// Rank 0 in needs_you comes before child_blocked's rank 1.
		boardRow("urgent_top", "", needsYou, 0, 6*time.Minute),
		boardRow("review_1", "", pendingReview, 2, 5*time.Minute),
		boardRow("someday_1", "", someday, 0, 4*time.Minute),
		// Open work is never hidden under a done parent.
		boardRow("done_parent", "", done, 1, 20*time.Minute),
		boardRow("open_child_of_done", "done_parent", plainTodo, 0, 3*time.Minute),
		// A cycle in part_of drops neither.
		boardRow("cycle_a", "cycle_b", waiting, 1, 2*time.Minute),
		boardRow("cycle_b", "cycle_a", waiting, 2, time.Minute),
	}
	got := projectBoard(in, nil)
	reversed := slices.Clone(in)
	slices.Reverse(reversed)
	if rev := projectBoard(reversed, nil); !reflect.DeepEqual(got, rev) {
		t.Fatalf("board projection not deterministic on reversed input:\ngot: %+v\nrev: %+v", got, rev)
	}

	total := 0
	for i, g := range got.StatusGroups {
		if g.Key != assistantwire.TodoBoardSectionKeys[i] {
			t.Fatalf("status_groups[%d].key = %q, want %q", i, g.Key, assistantwire.TodoBoardSectionKeys[i])
		}
		total += g.TotalCount
	}
	if total != len(in) {
		t.Fatalf("sum(status_groups.total_count) = %d, want %d", total, len(in))
	}
	for _, want := range []struct {
		key     assistantwire.TodoBoardSectionKey
		total   int
		entries []wireids.TodoID
	}{
		{needsYou, 2, ids("urgent_top", "child_blocked")},
		{inProgress, 2, ids("goal_1")},
		{pendingReview, 1, ids("review_1")},
		{waiting, 3, ids("cycle_a", "cycle_b")},
		{plainTodo, 1, ids("open_child_of_done")},
		{someday, 1, ids("someday_1")},
		{done, 2, ids("done_parent")},
	} {
		g := statusGroup(t, got, want.key)
		if g.TotalCount != want.total || g.VisibleCount != len(want.entries) || !reflect.DeepEqual(entryIDs(g), want.entries) {
			t.Errorf("%s = total %d visible %d %v, want total %d %v", want.key, g.TotalCount, g.VisibleCount, entryIDs(g), want.total, want.entries)
		}
	}
	goal := statusGroup(t, got, inProgress).Entries[0]
	if !reflect.DeepEqual(goal.FoldedChildIds, ids("child_work", "grandchild_wait", "child_done")) || goal.FoldedCount != 3 ||
		!reflect.DeepEqual(goal.SurfacedChildIds, ids("child_blocked")) {
		t.Fatalf("goal_1 = %+v, want three folded and child_blocked surfaced", goal)
	}
	// The counts carry direct steps with their parents, whatever the groups show.
	want := assistantwire.TodoBoardCounts{NeedsYou: 1, InProgress: 1, PendingReview: 1, Todo: 1, Someday: 1, Done: 1, OpenTotal: 4}
	if got.Counts != want {
		t.Fatalf("counts = %+v, want %+v", got.Counts, want)
	}
}

func TestBoardProjectionDirectionGroupsAndOrdering(t *testing.T) {
	directed := func(r *fakeRow, own, origin string) *fakeRow {
		r.ownDirection, r.origin = own, origin
		return r
	}
	got := projectBoard([]*fakeRow{
		directed(boardRow("t_override", "", needsYou, 0, 0), "dir_beta", "dir_alpha"),
		directed(boardRow("t_origin_fallback", "", inProgress, 0, time.Minute), "", "dir_alpha"),
		directed(boardRow("t_gamma_1", "", waiting, 0, 2*time.Minute), "dir_gamma", ""),
		directed(boardRow("t_gamma_2", "", done, 0, 3*time.Minute), "dir_gamma", ""),
		directed(boardRow("t_delta_1", "", waiting, 1, 4*time.Minute), "dir_delta", ""),
		directed(boardRow("t_ungrouped", "", needsYou, 1, 5*time.Minute), "", "conv_main"), // no direction of that name
	}, map[string]string{"dir_alpha": "Alpha", "dir_beta": "Beta", "dir_gamma": "Gamma", "dir_delta": "Delta"})

	// Needs you first, then in progress, then the bigger group; the ungrouped last even when it needs you.
	type group struct {
		id, label string
		counts    assistantwire.TodoBoardDirectionCounts
		todos     []wireids.TodoID
	}
	var groups []group
	for _, g := range got.DirectionGroups {
		groups = append(groups, group{string(g.DirectionID), g.Label, g.Counts, g.TodoIds})
	}
	type counts = assistantwire.TodoBoardDirectionCounts
	want := []group{
		{"dir_beta", "Beta", counts{NeedsYou: 1, Total: 1}, ids("t_override")},
		{"dir_alpha", "Alpha", counts{InProgress: 1, Total: 1}, ids("t_origin_fallback")},
		{"dir_gamma", "Gamma", counts{Waiting: 1, Done: 1, Total: 2}, ids("t_gamma_1", "t_gamma_2")},
		{"dir_delta", "Delta", counts{Waiting: 1, Total: 1}, ids("t_delta_1")},
		{"", "", counts{NeedsYou: 1, Total: 1}, ids("t_ungrouped")},
	}
	if !reflect.DeepEqual(groups, want) {
		t.Fatalf("direction groups =\n%+v\nwant\n%+v", groups, want)
	}
}

func TestBoardProjectionSidebarTree(t *testing.T) {
	in := []*fakeRow{
		boardRow("wait_1", "", waiting, 0, 0), boardRow("review_1", "", pendingReview, 1, 0), boardRow("goal_ip", "", inProgress, 0, 0),
		boardRow("goal_child_ip", "goal_ip", inProgress, 2, 0), boardRow("goal_child_ny", "goal_ip", needsYou, 0, 0),
		boardRow("someday_1", "", someday, 0, 0), boardRow("done_1", "", done, 0, 0),
	}
	for _, r := range in[:3] {
		r.ownDirection = "dir_1"
	}
	got := projectBoard(in, map[string]string{"dir_1": "Core"})
	// Open visible nodes only: neither someday nor done, and a folded step under its goal.
	nodes := []wireids.TodoID{}
	for _, n := range got.SidebarTree {
		nodes = append(nodes, n.TodoID)
	}
	if want := ids("goal_child_ny", "goal_ip", "review_1", "wait_1"); !reflect.DeepEqual(nodes, want) {
		t.Fatalf("sidebar_tree order = %v, want %v", nodes, want)
	}
	if n := got.SidebarTree[1]; n.Section != inProgress || n.ItemType != db.ItemTypeTask || n.DirectionID != "dir_1" || n.FoldedCount != 1 ||
		!reflect.DeepEqual(n.ChildIds, ids("goal_child_ip")) || !reflect.DeepEqual(n.SurfacedChildIds, ids("goal_child_ny")) ||
		n.NeedsYouCount != 1 || n.ActiveCount != 2 {
		t.Fatalf("goal_ip sidebar node = %+v", n)
	}
}
