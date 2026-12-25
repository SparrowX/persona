package agentdelivery

import "github.com/nwverse/persona/server/internal/db"

// LatestDecisions keeps a chronological suffix of at most maxRows rows fitting within maxBytes
// (preserving at least the latest decision) so long-running tasks cannot emit oversized supervision prompts.
func LatestDecisions(list []db.TodoDecisionRow, maxRows, maxBytes int) []db.TodoDecisionRow {
	if len(list) == 0 {
		return nil
	}
	if maxRows <= 0 || len(list) <= maxRows {
		maxRows = len(list)
	}
	start := len(list)
	usedBytes := 0
	minStart := len(list) - maxRows
	for i := len(list) - 1; i >= minStart; i-- {
		rowBytes := len(list[i].Question) + len(list[i].Choice) + len(list[i].Reason) + 128
		if i < len(list)-1 && maxBytes > 0 && usedBytes+rowBytes > maxBytes {
			break
		}
		usedBytes += rowBytes
		start = i
	}
	return list[start:]
}

// OwnerCannotStats sums the events of kind (the owner could not answer) by the supervisor conversation that asked, then by answer.
func OwnerCannotStats(events []db.WorkEvent, kind string) map[string]map[string]int {
	out := map[string]map[string]int{}
	for _, e := range events {
		if e.Kind != kind {
			continue
		}
		sup, _ := e.Detail["supervisor"].(string)
		resp, _ := e.Detail["response"].(string)
		if out[sup] == nil {
			out[sup] = map[string]int{}
		}
		out[sup][resp]++
	}
	return out
}
