package claude

import "time"

// CompactionElapsedSeconds projects a compaction report's age onto the coarse elapsed-seconds
// value the live card shows. The first report shows at least one second; afterwards the age is
// rounded down to whole reporting intervals so the displayed clock does not tick every second.
// This is the pure projection behind the node root's pluginCompactionLive wrapper.
func CompactionElapsedSeconds(now, started time.Time, everyS int) int {
	elapsed := int(now.Sub(started) / time.Second)
	every := max(1, everyS)
	if elapsed < every {
		return 1
	}
	return elapsed - elapsed%every
}
