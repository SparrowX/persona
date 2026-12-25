package todolist

import (
	"sort"
	"time"
)

// OrderAgents filters dismissed agents and orders active agents by LinkedAt descending
// followed by released agents by ReleasedAt descending.
func OrderAgents[A any](agents []A, dismissed func(A) bool, linkedAt func(A) time.Time, releasedAt func(A) *time.Time) []A {
	out := make([]A, 0, len(agents))
	if len(agents) == 0 {
		return out
	}
	var curr, past []A
	for _, a := range agents {
		if dismissed(a) {
			continue
		}
		if releasedAt(a) == nil {
			curr = append(curr, a)
		} else {
			past = append(past, a)
		}
	}
	if len(curr) > 1 {
		sort.Slice(curr, func(i, j int) bool {
			return linkedAt(curr[i]).After(linkedAt(curr[j]))
		})
	}
	if len(past) > 1 {
		sort.Slice(past, func(i, j int) bool {
			ri, rj := releasedAt(past[i]), releasedAt(past[j])
			if ri != nil && rj != nil {
				return ri.After(*rj)
			}
			return false
		})
	}
	out = append(out, curr...)
	out = append(out, past...)
	return out
}
