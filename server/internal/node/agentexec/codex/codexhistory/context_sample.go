package codexhistory

import "time"

// CarryContextSample preserves a Codex request's context sample across a
// bounded tail read that starts at a quota replay whose original request is
// outside the tail. It never re-dates that same request or revives context
// already compacted away.
func CarryContextSample(
	prevTokens int, prevAt time.Time, prevTotal int64,
	curTokens int, curAt time.Time, curTotal int64,
	compacted bool,
) (tokens int, at time.Time, total int64) {
	if curTotal > 0 && curTotal <= prevTotal && !compacted {
		curTokens, curAt = prevTokens, prevAt
	}
	return curTokens, curAt, max(curTotal, prevTotal)
}
