package livesnapshot

import (
	"slices"

	"github.com/nwverse/persona/server/internal/prompts"
)

// Scope selects rows from the cached snapshot. A named conversation sees tasks it assigned or supervises.
// An empty scope sees every conversation and personal to-dos. The selected lists do not share the cached slices.
func Scope(snap prompts.Snapshot, scope string) prompts.Snapshot {
	mine := func(o prompts.SnapshotOwner) bool { return owns(scope, o) }
	snap.Scoped = scope != ""
	// Count unstarted tasks even when active work fills all the detail slots. The same
	// IDs must stay out of the index or their titles and links would still use the budget.
	skipIndex := map[string]bool{}
	var unstarted int
	snap.Tasks, _ = firstOf(snap.Tasks, TaskLimit, func(t prompts.SnapshotTask) bool {
		if !mine(t.Owner) {
			return false
		}
		if !t.Unstarted {
			return true
		}
		skipIndex[t.ID] = true
		unstarted++
		return unstarted <= unstartedLimit
	})
	for _, t := range snap.Tasks {
		delete(skipIndex, t.ID)
	}
	snap.UnstartedHidden = len(skipIndex)
	for i := range snap.Tasks {
		t := &snap.Tasks[i]
		if snap.Scoped || (t.Unstarted && snap.UnstartedHidden > 0) {
			skipIndex[t.ID] = true // the selected preview already has a detail row
		}
		if snap.Scoped {
			t.OriginID, t.OriginTitle, t.OriginLink = "", "", ""
			t.SupervisedElsewhere = false
		}
	}
	snap.Approvals, _ = firstOf(snap.Approvals, approvalLimit, func(a prompts.SnapshotApproval) bool { return mine(a.Owner) })
	var accepts int
	snap.Unaccepted, accepts = firstOf(snap.Unaccepted, acceptLimit, func(a prompts.SnapshotAccept) bool { return mine(a.Owner) })
	if snap.Scoped {
		snap.UnacceptedTotal = accepts
	}
	snap.OpenTodos, _ = firstOf(snap.OpenTodos, OpenTodoLimit, func(t prompts.SnapshotOpenTodo) bool {
		return mine(t.Owner) && !skipIndex[t.ID]
	})
	return snap
}

// owns reports whether a conversation scoped to scope lists what o owns. A personal to-do has neither an origin nor a
// supervisor, so only an unscoped snapshot ("") lists it.
func owns(scope string, o prompts.SnapshotOwner) bool {
	return scope == "" || o.Origin == scope || o.Supervisor == scope
}

// Direct is snap for the direct prompt profile's snapshot: Scope applied when scoped, and the to-do index cut to the
// failed starts scope owns (the only rows the direct snapshot reads from it), taken before Scope, which drops a to-do
// from the index when its task has a detail row the direct snapshot never shows.
func Direct(snap prompts.Snapshot, scope string, scoped bool) prompts.Snapshot {
	if !scoped {
		return snap
	}
	failed, _ := firstOf(snap.OpenTodos, OpenTodoLimit, func(t prompts.SnapshotOpenTodo) bool { return t.Failed && owns(scope, t.Owner) })
	snap = Scope(snap, scope)
	snap.OpenTodos = failed
	return snap
}

const (
	TaskLimit      = 12  // detailed task rows
	OpenTodoLimit  = 100 // compact index rows
	unstartedLimit = 3   // unstarted tasks within the detail limit
	approvalLimit  = 10  // oldest tasks waiting for approval
	acceptLimit    = 8   // oldest tasks waiting to be verified
)

// firstOf is a new list of the first limit items of list that keep takes, and how many it takes in all.
func firstOf[T any](list []T, limit int, keep func(T) bool) ([]T, int) {
	var out []T
	n := 0
	for _, x := range list {
		if keep(x) {
			if n++; len(out) < limit {
				out = append(out, x)
			}
		}
	}
	return out, n
}

// MarkAskedBy is snap.Asked with the questions conversation machine/self asked marked Mine: only those are its to
// judge and close (#18759). A new list: asked is the cached snapshot's.
func MarkAskedBy(asked []prompts.SnapshotAsked, machine, self string) []prompts.SnapshotAsked {
	out := slices.Clone(asked)
	for i := range out {
		out[i].Mine = self != "" && out[i].Asker == self && out[i].AskerMachine == machine
	}
	return out
}
