// Wave 12-3b Codex queue edit planning: validate the kept indices and split
// them into entries to delete and entries to re-add after a reorder. The wire
// calls and queue cache stay in the node root.
package assistant

import (
	"slices"

	"github.com/nwverse/persona/server/internal/node/codexqueue"
	"github.com/nwverse/persona/server/internal/proto"
)

// PlanCodexQueueEdit projects the queue entries into display texts and images,
// validates the keep-index list and partitions the edit. ok is false when a
// kept index is out of range or repeated; the returned texts/images still
// populate the edit answer the caller returns with the conflict refusal.
func PlanCodexQueueEdit(entries []CodexQueueEntry, keep []int) (queue []string, images [][]proto.Image, drop, again []int, ok bool) {
	queue = make([]string, len(entries))
	for i, e := range entries {
		queue[i] = codexqueue.DisplayText(e.Text())
	}
	images = CodexQueueImages(entries)
	seen := map[int]bool{}
	for _, k := range keep {
		if k < 0 || k >= len(entries) || seen[k] {
			return queue, images, nil, nil, false
		}
		seen[k] = true
	}
	same := 0
	for same < len(keep) && keep[same] == same {
		same++
	}
	if slices.IsSorted(keep[same:]) {
		for i := same; i < len(entries); i++ {
			if !seen[i] {
				drop = append(drop, i)
			}
		}
	} else {
		for i := same; i < len(entries); i++ {
			drop = append(drop, i)
		}
		again = keep[same:]
	}
	return queue, images, drop, again, true
}
