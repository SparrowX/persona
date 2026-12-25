package pushburst

import "time"

// InWindow reports whether t falls inside the daily window from start to end ("HH:MM", 00:00–23:59), read in zone tz (an
// IANA name) or else in fallback, or else in UTC: the zone the hub runs in, never the machine's (tzguard). The window may
// cross midnight; start == end, or a time that does not read, is no window.
func InWindow(t time.Time, start, end, tz string, fallback *time.Location) bool {
	from, ok1 := clockMinutes(start)
	to, ok2 := clockMinutes(end)
	if !ok1 || !ok2 || from == to {
		return false
	}
	loc := fallback
	if tz != "" {
		if l, err := time.LoadLocation(tz); err == nil {
			loc = l
		}
	}
	if loc == nil {
		loc = time.UTC
	}
	lt := t.In(loc)
	now := lt.Hour()*60 + lt.Minute()
	if from < to {
		return now >= from && now < to
	}
	return now >= from || now < to // across midnight
}

// ValidWindow reports whether both times and the zone (empty: none given) read.
func ValidWindow(start, end, tz string) bool {
	_, ok1 := clockMinutes(start)
	_, ok2 := clockMinutes(end)
	if tz != "" {
		if _, err := time.LoadLocation(tz); err != nil {
			return false
		}
	}
	return ok1 && ok2
}

// clockMinutes reads "HH:MM" (00:00–23:59) as minutes after midnight.
func clockMinutes(s string) (int, bool) {
	if len(s) != 5 || s[2] != ':' {
		return 0, false
	}
	d := func(b byte) (int, bool) { return int(b - '0'), b >= '0' && b <= '9' }
	h1, ok1 := d(s[0])
	h2, ok2 := d(s[1])
	m1, ok3 := d(s[3])
	m2, ok4 := d(s[4])
	h, m := h1*10+h2, m1*10+m2
	if !ok1 || !ok2 || !ok3 || !ok4 || h > 23 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
}
