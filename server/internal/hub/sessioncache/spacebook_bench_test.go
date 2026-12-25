package sessioncache

import (
	"fmt"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// spaceRows is a computer's list of n sessions, five to a workspace.
func spaceRows(n int) []proto.Session {
	list := make([]proto.Session, n)
	for i := range list {
		list[i] = in(fmt.Sprintf("00000000-0000-4000-8000-%012d", i), fmt.Sprintf("repo::/home/example/work/tree-%03d", i/5), fmt.Sprintf("feature/task-%03d", i/5))
	}
	return list
}

// What the book adds to each list a computer sends (500 sessions in 100 workspaces): when the sessions are where they
// were, in another order, and when one went and another came.
func BenchmarkSpaceBookTake(b *testing.B) {
	list := spaceRows(501)
	first, last := list[:500], list[1:]
	moved := append([]proto.Session{list[250]}, slices.Delete(slices.Clone(first), 250, 251)...)
	for _, c := range []struct {
		name  string
		lists [2][]proto.Session
	}{{"same_places", [2][]proto.Session{first, moved}}, {"one_came_one_went", [2][]proto.Session{first, last}}} {
		b.Run(c.name, func(b *testing.B) {
			var book SpaceBook
			b.ReportAllocs()
			for i := 0; b.Loop(); i++ {
				if book.Take("studio", c.lists[i%2], bookedAt) != nil {
					b.Fatal("renamed")
				}
			}
		})
	}
}
