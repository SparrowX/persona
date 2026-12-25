package codexhome

import "maps"

// ListCoverage decides which homes one session list may leave unread and still be complete. The hub drops the state
// marks of sessions a complete list does not have, so a home counts as listed only when every row it had is carried
// over and nothing can have added one:
//
//   - the check never got a turn (no worker slot, or the list's budget was spent); a home that was tried and stalled
//     or failed says something is wrong with it, and stays missing;
//   - an earlier list read the home, and no thread of it was registered since;
//   - a complete process scan found no Codex process in it, no app-server is connected for it, and every row carried
//     over was offline.
type ListCoverage struct {
	listed  map[string]int // home -> its threads when a list last read it
	threads map[string]int // home -> its threads known to this list
	active  map[string]bool
	scanned bool
}

// NewListCoverage starts a list over homes. listed is what the last list published, procs the Codex processes per home,
// and scanned whether that process scan was complete.
func NewListCoverage(homes []string, listed, procs map[string]int, scanned bool) *ListCoverage {
	c := &ListCoverage{listed: maps.Clone(listed), threads: make(map[string]int, len(homes)), active: map[string]bool{}, scanned: scanned}
	for _, home := range homes {
		c.threads[home] = 0
	}
	for home, count := range procs {
		if count > 0 {
			c.active[home] = true
		}
	}
	return c
}

// Thread counts one registered thread of home.
func (c *ListCoverage) Thread(home string) { c.threads[home]++ }

// Activate records that home is in use, whatever the process scan saw.
func (c *ListCoverage) Activate(home string) { c.active[home] = true }

// Carries reports whether home, left unread for reason, is listed by its earlier rows.
func (c *ListCoverage) Carries(home, reason string) bool {
	if c == nil || !c.scanned || c.active[home] || reason != ReasonWorkerSlotsBusy && reason != ReasonListBudgetSpent {
		return false
	}
	listed, seen := c.listed[home]
	return seen && listed == c.threads[home]
}

// Missing counts the unread homes (home -> reason) that make the list incomplete.
func (c *ListCoverage) Missing(unread map[string]string) int {
	missing := 0
	for home, reason := range unread {
		if !c.Carries(home, reason) {
			missing++
		}
	}
	return missing
}

// Published is what the next list starts from: a home this one read has its threads now, an unread one what it had.
func (c *ListCoverage) Published(unread func(home string) bool) map[string]int {
	next := make(map[string]int, len(c.threads))
	for home, threads := range c.threads {
		if !unread(home) {
			next[home] = threads
		} else if listed, seen := c.listed[home]; seen {
			next[home] = listed
		}
	}
	return next
}
