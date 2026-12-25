package main

import (
	"strconv"
	"strings"
	"time"
)

// msTime reads one of ClickUp's times: Unix milliseconds as a decimal string ("1508369194377"). A task without the
// time has null there, which decodes to "".
func msTime(raw string) (time.Time, bool) {
	ms, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	if err != nil || ms <= 0 {
		return time.Time{}, false
	}
	return time.UnixMilli(ms), true
}

// zoneOf is the named time zone. An empty or unknown name is this machine's local zone, as the extension protocol
// asks: the manager leaves the name empty when it uses its own zone.
func zoneOf(name string) *time.Location {
	if name = strings.TrimSpace(name); name != "" {
		if loc, err := time.LoadLocation(name); err == nil {
			return loc
		}
	}
	return time.Local
}

// dayIn is the calendar day of a ClickUp time in the named zone, for a person to read; "" when the task has none. A
// value that is not a millisecond count is shown as ClickUp sent it.
func dayIn(raw, zone string) string {
	if t, ok := msTime(raw); ok {
		return t.In(zoneOf(zone)).Format(time.DateOnly)
	}
	return strings.TrimSpace(raw)
}

// stampIn is a ClickUp time as RFC 3339 in the named zone, for the assistant; "none" when the task has none.
func stampIn(raw, zone string) string {
	if t, ok := msTime(raw); ok {
		return t.In(zoneOf(zone)).Format(time.RFC3339)
	}
	if raw = strings.TrimSpace(raw); raw != "" {
		return raw
	}
	return "none"
}

// joinParts joins the nonempty parts of a row's subtitle, so a missing one leaves no dangling separator.
func joinParts(parts ...string) string {
	var out []string
	for _, part := range parts {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return strings.Join(out, " · ")
}
