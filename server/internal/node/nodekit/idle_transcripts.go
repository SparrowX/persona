package nodekit

import (
	"cmp"
	"slices"
)

// Transcripts of sessions at rest kept parsed beside the live ones: MinIdleTranscripts of them however many sessions
// are live (a read used to drop the very transcript it opened once the live ones filled the cache), and at most
// maxIdleTranscriptBytes of transcript parsed, except the one used last.
const (
	MinIdleTranscripts     = 8
	maxIdleTranscriptBytes = 256 << 20
)

// IdleTranscriptsToDrop is which of the idle sessions' parsed transcripts to let go, the least recently used first to
// go, so that with the live ones at most limit stay. used orders them by their last use, parsed is how many bytes of
// a transcript are kept parsed. It sorts idle in place.
func IdleTranscriptsToDrop(idle []string, live, limit int, used func(id string) uint64, parsed func(id string) int64) []string {
	slices.SortFunc(idle, func(a, b string) int { return cmp.Compare(used(b), used(a)) })
	keep, bytes := max(limit-live, MinIdleTranscripts), int64(0)
	for i, id := range idle {
		bytes += parsed(id)
		if i > 0 && (i >= keep || bytes > maxIdleTranscriptBytes) {
			return idle[i:]
		}
	}
	return nil
}
