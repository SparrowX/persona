package kb

import (
	"slices"
	"time"
)

// ObservedRecentEntries applies the EntryObservedAt semantics to the recent
// window: it keeps entries whose max(updated, first seen) lies in
// [since, until) and returns them newest observed first, with the update time
// as a stable tie breaker. Entries without a first-seen timestamp fall back to
// their update time inside EntryObservedAt, preserving the source-time fallback.
// The input slice is not modified.
func ObservedRecentEntries(entries []Entry, since, until time.Time) []Entry {
	out := slices.Clone(entries)
	out = slices.DeleteFunc(out, func(en Entry) bool {
		at := EntryObservedAt(en)
		return at.Before(since) || (!until.IsZero() && !at.Before(until))
	})
	slices.SortStableFunc(out, func(a, b Entry) int {
		if c := EntryObservedAt(b).Compare(EntryObservedAt(a)); c != 0 {
			return c
		}
		return b.Updated.Compare(a.Updated)
	})
	return out
}
