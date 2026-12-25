package gates_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/task/gates"
	"pgregory.net/rapid"
)

// childrenOfLinks lists the to-dos whose continuation is cur, as task_brief_plan.go walks the brief links. Loose
// also takes a to-do with no continuation as a child of an empty cur, as the walk did from #41303 until #41597.
func childrenOfLinks(links map[string]string, loose bool) func(string) []string {
	return func(cur string) []string {
		var out []string
		for todo, continues := range links {
			if continues == cur && (loose || continues != "") {
				out = append(out, todo)
			}
		}
		return out
	}
}

// modelOpenSuccessor is the walk before #41303: level by level from start, the to-dos that continue one of the level
// and were not seen yet, in sorted order; the first open one is the successor. A to-do with no continuation continues
// nothing, so an empty start has no successor.
func modelOpenSuccessor(start string, links map[string]string, open map[string]bool) (string, bool) {
	seen := map[string]bool{start: true}
	level := []string{start}
	for len(level) > 0 {
		var next []string
		for todo, continues := range links {
			if continues != "" && slices.Contains(level, continues) && !seen[todo] {
				next = append(next, todo)
			}
		}
		slices.Sort(next)
		for _, todo := range next {
			seen[todo] = true
			if open[todo] {
				return todo, true
			}
		}
		level = next
	}
	return "", false
}

// A task planned on an existing to-do with no continuation asks for the successor of an empty id. Two open to-dos
// with no continuation are not its successors (#41597: from #41303 they were, so the plan was refused).
func TestFindOpenSuccessorOfAnEmptyIDIsNone(t *testing.T) {
	links := map[string]string{"todo_a": "", "todo_b": ""}
	open := func(string) bool { return true }
	for _, loose := range []bool{false, true} {
		if got, ok := gates.FindOpenSuccessor("", childrenOfLinks(links, loose), open); ok {
			t.Fatalf("loose=%v: successor of an empty id = %q", loose, got)
		}
	}
}

// For any continuation links (each to-do continues one other or none, cycles included), any open set and any start,
// empty or not, FindOpenSuccessor returns what the model walk returns, whichever way the links are listed.
func TestFindOpenSuccessorProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 8).Draw(rt, "todos")
		ids := make([]string, n)
		for i := range ids {
			ids[i] = fmt.Sprintf("todo_%d", i)
		}
		targets := append([]string{""}, ids...)
		links, open := map[string]string{}, map[string]bool{}
		for _, id := range ids {
			links[id] = rapid.SampledFrom(targets).Draw(rt, "continues_"+id)
			open[id] = rapid.Bool().Draw(rt, "open_"+id)
		}
		start := rapid.SampledFrom(targets).Draw(rt, "start")
		loose := rapid.Bool().Draw(rt, "loose")
		got, ok := gates.FindOpenSuccessor(start, childrenOfLinks(links, loose), func(id string) bool { return open[id] })
		want, wantOK := modelOpenSuccessor(start, links, open)
		if got != want || ok != wantOK {
			rt.Fatalf("start %q links %v open %v loose %v: got %q %v, want %q %v", start, links, open, loose, got, ok, want, wantOK)
		}
	})
}
