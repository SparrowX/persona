package nodekit

import (
	"fmt"
	"slices"
	"testing"
)

func TestIdleTranscriptsToDrop(t *testing.T) {
	const big = maxIdleTranscriptBytes/2 + 1
	for _, c := range []struct {
		name        string
		idle, live  int
		size        int64
		wantDropped int
	}{
		{"room for all", 40, 8, 1, 0},
		{"over the limit", 45, 8, 1, 5},
		{"live sessions fill the cache", MinIdleTranscripts + 3, 60, 1, 3},
		{"one at rest beside them", 1, 60, 1, 0},
		{"two big ones pass the byte bound", 3, 0, big, 2},
		{"the last used stays however big", 1, 0, 4 * big, 0},
		{"none", 0, 60, 1, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			var ids []string
			use := map[string]uint64{}
			for i := range c.idle {
				id := fmt.Sprintf("s%02d", i)
				ids, use[id] = append(ids, id), uint64(i)
			}
			drop := IdleTranscriptsToDrop(slices.Clone(ids), c.live, 48, func(id string) uint64 { return use[id] }, func(string) int64 { return c.size })
			slices.Sort(drop)
			if !slices.Equal(drop, ids[:c.wantDropped]) {
				t.Fatalf("dropped %v, want the %d least recently used", drop, c.wantDropped)
			}
		})
	}
}
