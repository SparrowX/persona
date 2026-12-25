package supervisequeue

import (
	"maps"
	"strconv"
	"testing"

	"pgregory.net/rapid"
)

// A failed checkpoint must be discardable. Replaying it after a newer signal
// arrived must not replace that signal or arm a second in-memory retry.
func TestDeferredCheckpoint(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var pending map[string]testSignal
		for step := range rapid.IntRange(1, 30).Draw(t, "steps") {
			g := testSignal{todo: rapid.SampledFrom([]string{"a", "b", "c"}).Draw(t, "todo"), kind: "review", key: strconv.Itoa(step)}
			if rapid.Bool().Draw(t, "ack") {
				delete(pending, g.id())
			}
			before := maps.Clone(pending)
			next, staged := WithDeferred(pending, []testSignal{g, g}, testSignal.id)
			if !maps.Equal(before, pending) {
				t.Fatal("staging mutated the durable snapshot")
			}
			if _, found := before[g.id()]; found {
				if len(staged) != 0 || !maps.Equal(before, next) {
					t.Fatal("replay replaced pending work")
				}
			} else if len(staged) != 1 || staged[0] != g || next[g.id()] != g || len(next) != len(before)+1 {
				t.Fatal("missing or duplicate retry")
			}
			if rapid.Bool().Draw(t, "commit") {
				pending = next
			}
		}
	})
}
