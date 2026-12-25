package cronrule

// Property tests for the shared 5-field cron rule.
//
// Each generated rule carries its own explicit field sets, so the oracle below
// checks that Next/NextRuns land on a wall clock allowed by the generated
// fields (including Vixie day-of-month/day-of-week OR semantics) and that
// consecutive runs are strictly increasing in both actual and wall time with
// at least the rule's gap between them; only a daily rule (Gap == 24h) may
// cross a shortened spring-forward civil day closer than 24h, and it must
// still advance to a later civil date. The wall-clock contract is restated
// from the package comment; no internal matching helper is called.
//
// Pure and deterministic: no clock, network or goroutines.

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"pgregory.net/rapid"
)

type rapidCronSpec struct {
	name             string
	expr             string
	minutes, hours   []int
	dom, months, dow []int
	domStar, dowStar bool
}

func rapidInts(from, to int) []int {
	out := make([]int, 0, to-from+1)
	for v := from; v <= to; v++ {
		out = append(out, v)
	}
	return out
}

func rapidStep(from, to, step int) []int {
	var out []int
	for v := from; v <= to; v += step {
		out = append(out, v)
	}
	return out
}

func rapidCronTemplates() []rapidCronSpec {
	allDays := rapidInts(1, 31)
	allMonths := rapidInts(1, 12)
	allDow := rapidInts(0, 6)
	allHours := rapidInts(0, 23)
	return []rapidCronSpec{
		{name: "weekdays", expr: "*/30 9-18 * * 1-5", minutes: rapidStep(0, 30, 30), hours: rapidInts(9, 18),
			dom: allDays, months: allMonths, dow: rapidInts(1, 5), domStar: true},
		{name: "daily", expr: "0 9 * * *", minutes: []int{0}, hours: []int{9},
			dom: allDays, months: allMonths, dow: allDow, domStar: true, dowStar: true},
		{name: "halfhour", expr: "*/30 * * * *", minutes: rapidStep(0, 30, 30), hours: allHours,
			dom: allDays, months: allMonths, dow: allDow, domStar: true, dowStar: true},
		{name: "every5", expr: "*/5 * * * *", minutes: rapidStep(0, 55, 5), hours: allHours,
			dom: allDays, months: allMonths, dow: allDow, domStar: true, dowStar: true},
		{name: "hourly", expr: "0 * * * *", minutes: []int{0}, hours: allHours,
			dom: allDays, months: allMonths, dow: allDow, domStar: true, dowStar: true},
		{name: "pairs", expr: "0,55 9,10 * * *", minutes: []int{0, 55}, hours: []int{9, 10},
			dom: allDays, months: allMonths, dow: allDow, domStar: true, dowStar: true},
		{name: "wrap_hours", expr: "55 23,0 * * *", minutes: []int{55}, hours: []int{23, 0},
			dom: allDays, months: allMonths, dow: allDow, domStar: true, dowStar: true},
		{name: "sunday7", expr: "0 9 * * 7", minutes: []int{0}, hours: []int{9},
			dom: allDays, months: allMonths, dow: []int{0}, domStar: true},
		{name: "weekend", expr: "0 9 * * 6-7", minutes: []int{0}, hours: []int{9},
			dom: allDays, months: allMonths, dow: []int{6, 0}, domStar: true},
		{name: "sunday_range", expr: "0 9 * * 5-7", minutes: []int{0}, hours: []int{9},
			dom: allDays, months: allMonths, dow: []int{5, 6, 0}, domStar: true},
		{name: "dom_or_dow", expr: "0 9 13 * 5", minutes: []int{0}, hours: []int{9},
			dom: []int{13}, months: allMonths, dow: []int{5}},
		{name: "odd_mondays", expr: "0 9 */2 * 1", minutes: []int{0}, hours: []int{9},
			dom: rapidStep(1, 31, 2), months: allMonths, dow: []int{1}, domStar: true},
		{name: "month_end", expr: "0 10 31 * *", minutes: []int{0}, hours: []int{10},
			dom: []int{31}, months: allMonths, dow: allDow, dowStar: true},
		{name: "leap", expr: "0 9 29 2 *", minutes: []int{0}, hours: []int{9},
			dom: []int{29}, months: []int{2}, dow: allDow, dowStar: true},
		{name: "feb_ends", expr: "0 9 28-31 2 *", minutes: []int{0}, hours: []int{9},
			dom: rapidInts(28, 31), months: []int{2}, dow: allDow, dowStar: true},
		{name: "named_month", expr: "0 9 * JAN,JUL *", minutes: []int{0}, hours: []int{9},
			dom: allDays, months: []int{1, 7}, dow: allDow, domStar: true, dowStar: true},
		{name: "named_dow", expr: "0 9 * * MON-FRI", minutes: []int{0}, hours: []int{9},
			dom: allDays, months: allMonths, dow: rapidInts(1, 5), domStar: true},
		{name: "alias_daily", expr: "@daily", minutes: []int{0}, hours: []int{0},
			dom: allDays, months: allMonths, dow: allDow, domStar: true, dowStar: true},
		{name: "alias_weekly", expr: "@weekly", minutes: []int{0}, hours: []int{0},
			dom: allDays, months: allMonths, dow: []int{0}, domStar: true},
		{name: "alias_monthly", expr: "@monthly", minutes: []int{0}, hours: []int{0},
			dom: []int{1}, months: allMonths, dow: allDow, dowStar: true},
		{name: "alias_yearly", expr: "@yearly", minutes: []int{0}, hours: []int{0},
			dom: []int{1}, months: []int{1}, dow: allDow, dowStar: true},
		{name: "alias_hourly", expr: "@hourly", minutes: []int{0}, hours: allHours,
			dom: allDays, months: allMonths, dow: allDow, domStar: true, dowStar: true},
		{name: "dst_fall", expr: "30 1 * * *", minutes: []int{30}, hours: []int{1},
			dom: allDays, months: allMonths, dow: allDow, domStar: true, dowStar: true},
		{name: "dst_spring", expr: "30 2 * * *", minutes: []int{30}, hours: []int{2},
			dom: allDays, months: allMonths, dow: allDow, domStar: true, dowStar: true},
		{name: "dst_multi", expr: "0,30 2 * * *", minutes: []int{0, 30}, hours: []int{2},
			dom: allDays, months: allMonths, dow: allDow, domStar: true, dowStar: true},
		{name: "dst_multi_hours", expr: "0,30 2,3 * * *", minutes: []int{0, 30}, hours: []int{2, 3},
			dom: allDays, months: allMonths, dow: allDow, domStar: true, dowStar: true},
		{name: "dst_every5", expr: "*/5 2 * * *", minutes: rapidStep(0, 55, 5), hours: []int{2},
			dom: allDays, months: allMonths, dow: allDow, domStar: true, dowStar: true},
		{name: "lord_howe", expr: "20,35 2 * * *", minutes: []int{20, 35}, hours: []int{2},
			dom: allDays, months: allMonths, dow: allDow, domStar: true, dowStar: true},
		{name: "troll", expr: "0 2,3 * * *", minutes: []int{0}, hours: []int{2, 3},
			dom: allDays, months: allMonths, dow: allDow, domStar: true, dowStar: true},
	}
}

// rapidDrawCronSpec draws a cron template or a structured field combination for random exploration.
// Deterministic witnesses in the semantic, clock-change, rejection and text tests cover every
// required branch; rapid.Check adds randomized combinations and values.
func rapidDrawCronSpec(t *rapid.T) rapidCronSpec {
	templates := rapidCronTemplates()
	find := func(name string) rapidCronSpec {
		for _, spec := range templates {
			if spec.name == name {
				return spec
			}
		}
		t.Fatalf("missing template %q", name)
		return rapidCronSpec{}
	}
	allDays := rapidInts(1, 31)
	allMonths := rapidInts(1, 12)
	allDow := rapidInts(0, 6)
	switch rapid.IntRange(0, 6).Draw(t, "category") {
	case 0: // aliases (optionally upper case)
		spec := rapid.SampledFrom([]rapidCronSpec{
			find("alias_daily"), find("alias_weekly"), find("alias_monthly"), find("alias_yearly"),
			find("alias_hourly"),
		}).Draw(t, "alias")
		if rapid.Bool().Draw(t, "upper_alias") {
			spec.expr = strings.ToUpper(spec.expr)
		}
		return spec
	case 1: // both day fields restricted: Vixie OR semantics
		dom := rapid.SampledFrom([]struct {
			field string
			set   []int
		}{
			{"1", []int{1}}, {"15", []int{15}}, {"31", []int{31}}, {"1-15", rapidInts(1, 15)},
			{"28-31", rapidInts(28, 31)}, {"13", []int{13}},
		}).Draw(t, "dom")
		dow := rapid.SampledFrom([]struct {
			field string
			set   []int
		}{
			{"0", []int{0}}, {"5", []int{5}}, {"7", []int{0}}, {"1-5", rapidInts(1, 5)},
			{"6-7", []int{6, 0}}, {"MON-FRI", rapidInts(1, 5)}, {"SUN", []int{0}},
		}).Draw(t, "dow")
		month := rapid.SampledFrom([]struct {
			field string
			set   []int
		}{
			{"*", rapidInts(1, 12)}, {"1", []int{1}}, {"2", []int{2}}, {"JAN", []int{1}},
			{"JUL", []int{7}}, {"JAN,JUL", []int{1, 7}}, {"DEC", []int{12}},
		}).Draw(t, "month")
		minutes := []int{0}
		minuteField := "0"
		if rapid.Bool().Draw(t, "every5") {
			minutes = rapidStep(0, 55, 5)
			minuteField = "*/5"
		}
		return rapidCronSpec{
			name: "dom_dow", expr: fmt.Sprintf("%s 9 %s %s %s", minuteField, dom.field, month.field, dow.field),
			minutes: minutes, hours: []int{9}, dom: dom.set, months: month.set, dow: dow.set,
		}
	case 2: // step from star on day-of-month with a restricted day-of-week
		return find("odd_mondays")
	case 3: // Sunday as 7 and the weekend range
		return find("weekend")
	case 4: // leap day
		return find("leap")
	case 5: // 31st skipping short months
		return find("month_end")
	default: // shortest allowed gap
		if rapid.Bool().Draw(t, "random_hour") {
			hour := rapid.IntRange(0, 23).Draw(t, "hour")
			return rapidCronSpec{name: "every5_hour", expr: fmt.Sprintf("*/5 %d * * *", hour),
				minutes: rapidStep(0, 55, 5), hours: []int{hour}, dom: allDays, months: allMonths, dow: allDow,
				domStar: true, dowStar: true}
		}
		return rapid.SampledFrom([]rapidCronSpec{find("every5"), find("pairs"), find("dst_every5")}).Draw(t, "gap5")
	}
}

func rapidLoadZone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatalf("load %s: %v", name, err)
	}
	return loc
}

func rapidCronMatches(spec rapidCronSpec, at time.Time, loc *time.Location) bool {
	local := at.In(loc)
	if !slices.Contains(spec.minutes, local.Minute()) || !slices.Contains(spec.hours, local.Hour()) ||
		!slices.Contains(spec.months, int(local.Month())) {
		return false
	}
	domMatch := slices.Contains(spec.dom, local.Day())
	dowMatch := slices.Contains(spec.dow, int(local.Weekday()))
	if !spec.domStar && !spec.dowStar {
		return domMatch || dowMatch
	}
	return domMatch && dowMatch
}

// rapidOffsetStable reports whether loc's UTC offset is the same 12 hours before and after at: on such
// instants a run is never shifted or resolved from a repeated hour, so its wall clock must match the rule.
func rapidOffsetStable(at time.Time, loc *time.Location) bool {
	_, before := at.Add(-12 * time.Hour).In(loc).Zone()
	_, atOff := at.In(loc).Zone()
	_, after := at.Add(12 * time.Hour).In(loc).Zone()
	return before == atOff && atOff == after
}

// rapidCivilDate is the calendar date local time shows at t, written as UTC midnight.
func rapidCivilDate(t time.Time, loc *time.Location) time.Time {
	w := WallClock(t, loc)
	return time.Date(w.Year(), w.Month(), w.Day(), 0, 0, 0, 0, time.UTC)
}

func rapidCronAfter(t *rapid.T, loc *time.Location) time.Time {
	t.Helper()
	year := rapid.IntRange(2026, 2029).Draw(t, "year")
	month := rapid.IntRange(1, 12).Draw(t, "month")
	day := rapid.IntRange(1, 28).Draw(t, "day")
	hour := rapid.IntRange(0, 23).Draw(t, "hour")
	minute := rapid.IntRange(0, 59).Draw(t, "minute")
	second := rapid.SampledFrom([]int{0, 0, 30}).Draw(t, "second")
	return time.Date(year, time.Month(month), day, hour, minute, second, 0, loc)
}

type rapidCronTB interface {
	Helper()
	Fatalf(string, ...any)
}

func rapidCheckCronSpec(tb rapidCronTB, spec rapidCronSpec, zoneName string, loc *time.Location, after time.Time, hits map[string]int) {
	tb.Helper()
	rule, err := Parse(spec.expr, 5)
	if err != nil {
		tb.Fatalf("Parse(%q): %v", spec.expr, err)
	}
	if got := rule.Expr(); got != strings.Join(strings.Fields(spec.expr), " ") {
		tb.Fatalf("Expr() = %q for %q", got, spec.expr)
	}
	if rule.IsZero() {
		tb.Fatalf("parsed %q is the zero Rule", spec.expr)
	}
	gap := rule.Gap()
	if gap < 5 || gap > 24*60 {
		tb.Fatalf("%q: Gap() = %d, want 5..1440", spec.expr, gap)
	}
	// Boundary: the exact gap is accepted, one minute more is refused as too frequent.
	if _, err := Parse(spec.expr, gap); err != nil {
		tb.Fatalf("Parse(%q, gap=%d): %v", spec.expr, gap, err)
	}
	if gap < 24*60 {
		if _, err := Parse(spec.expr, gap+1); err == nil {
			tb.Fatalf("Parse(%q, gap=%d) succeeded past its gap %d", spec.expr, gap+1, gap)
		} else if !strings.Contains(err.Error(), "runs") {
			tb.Fatalf("Parse(%q, gap+1) error = %v, want the too-often refusal", spec.expr, err)
		}
		if hits != nil {
			hits["too_often"]++
		}
	}

	at := rule.Next(after, loc)
	if at.IsZero() {
		tb.Fatalf("%q in %s after %v: Next is zero", spec.expr, zoneName, after)
	}
	if !at.After(after) {
		tb.Fatalf("%q in %s: Next(%v) = %v, want strictly after", spec.expr, zoneName, after, at)
	}
	if at.Sub(after) > 5*366*24*time.Hour {
		tb.Fatalf("%q: Next(%v) = %v is over five years away", spec.expr, after, at)
	}
	if rapidOffsetStable(at, loc) && !rapidCronMatches(spec, at, loc) {
		tb.Fatalf("%q in %s: Next(%v) = %v (local %v) does not match the rule",
			spec.expr, zoneName, after, at, at.In(loc))
	}

	runs := rule.NextRuns(after, loc, 5)
	if len(runs) != 5 {
		tb.Fatalf("%q in %s: NextRuns returned %d runs", spec.expr, zoneName, len(runs))
	}
	cursor := after
	for i, run := range runs {
		if !run.Equal(rule.Next(cursor, loc)) {
			tb.Fatalf("%q: run %d = %v, iterative Next = %v", spec.expr, i, run, rule.Next(cursor, loc))
		}
		if !run.After(cursor) {
			tb.Fatalf("%q: run %d = %v is not after %v", spec.expr, i, run, cursor)
		}
		if i > 0 {
			if wall, prev := WallClock(run, loc), WallClock(runs[i-1], loc); !wall.After(prev) {
				tb.Fatalf("%q in %s: wall clock %v did not advance past %v", spec.expr, zoneName, wall, prev)
			}
			actualGap := run.Sub(runs[i-1])
			if actualGap <= 0 {
				tb.Fatalf("%q in %s: non-positive gap %v between %v and %v",
					spec.expr, zoneName, actualGap, runs[i-1], run)
			}
			if actualGap < time.Duration(gap)*time.Minute {
				if gap != 24*60 {
					tb.Fatalf("%q in %s: gap between %v and %v is %v, below %d minutes",
						spec.expr, zoneName, runs[i-1], run, actualGap, gap)
				}
				// A daily rule runs once per matched civil day; a spring-forward day is shorter than
				// 24 hours, but the run must still advance to a later civil date (no same-day double fire).
				if !rapidCivilDate(run, loc).After(rapidCivilDate(runs[i-1], loc)) {
					tb.Fatalf("%q in %s: daily rule ran twice on civil day %v: %v then %v",
						spec.expr, zoneName, rapidCivilDate(run, loc), runs[i-1], run)
				}
				if hits != nil {
					hits["dst_daily_shortened"]++
				}
			}
		}
		if rapidOffsetStable(run, loc) && !rapidCronMatches(spec, run, loc) {
			tb.Fatalf("%q in %s: run %v (local %v) does not match the rule",
				spec.expr, zoneName, run, run.In(loc))
		}
		cursor = run
	}

	if hits != nil {
		if strings.HasPrefix(spec.expr, "@") {
			hits["alias"]++
		}
		if !spec.domStar && !spec.dowStar {
			hits["dom_dow_or"]++
		}
		if spec.domStar && spec.name == "odd_mondays" {
			hits["star_step_dom"]++
		}
		if strings.Contains(spec.expr, "7") {
			hits["sunday_seven"]++
		}
		if gap == 5 {
			hits["gap_five"]++
		}
		if loc != time.UTC {
			hits["non_utc"]++
		}
	}
	if spec.name == "leap" {
		for i, run := range runs {
			local := run.In(loc)
			if local.Month() != time.February || local.Day() != 29 || local.Year()%4 != 0 {
				tb.Fatalf("leap run %d = %v, want February 29 of a leap year", i, local)
			}
		}
		if hits != nil {
			hits["leap_day"]++
		}
	}
	if spec.name == "month_end" {
		for i, run := range runs {
			if run.In(loc).Day() != 31 {
				tb.Fatalf("month_end run %d = %v, want day 31", i, run.In(loc))
			}
		}
		if hits != nil {
			hits["month_end"]++
		}
	}
	if spec.name == "weekend" {
		for i, run := range runs {
			if wd := run.In(loc).Weekday(); wd != time.Saturday && wd != time.Sunday {
				tb.Fatalf("weekend run %d = %v on %v, want Saturday or Sunday", i, run, wd)
			}
		}
		if hits != nil {
			hits["weekend"]++
		}
	}
}

func TestRapidCronNextSemanticsAndMonotonicity(t *testing.T) {
	zones := []struct {
		name string
		loc  *time.Location
	}{
		{"UTC", time.UTC},
		{"Asia/Taipei", rapidLoadZone(t, "Asia/Taipei")},
		{"Asia/Kolkata", rapidLoadZone(t, "Asia/Kolkata")},
		{"America/New_York", rapidLoadZone(t, "America/New_York")},
		{"Europe/Berlin", rapidLoadZone(t, "Europe/Berlin")},
		{"Australia/Lord_Howe", rapidLoadZone(t, "Australia/Lord_Howe")},
		{"Antarctica/Troll", rapidLoadZone(t, "Antarctica/Troll")},
	}
	hits := map[string]int{}
	for _, spec := range rapidCronTemplates() {
		for _, zone := range zones {
			after := time.Date(2026, 6, 15, 12, 34, 56, 0, zone.loc)
			rapidCheckCronSpec(t, spec, zone.name, zone.loc, after, hits)
		}
	}
	rapid.Check(t, func(t *rapid.T) {
		spec := rapidDrawCronSpec(t)
		zone := zones[rapid.IntRange(0, len(zones)-1).Draw(t, "zone")]
		rapidCheckCronSpec(t, spec, zone.name, zone.loc, rapidCronAfter(t, zone.loc), nil)
	})
	for _, key := range []string{"alias", "dom_dow_or", "star_step_dom", "sunday_seven", "gap_five", "non_utc",
		"leap_day", "month_end", "weekend", "too_often"} {
		if hits[key] == 0 {
			t.Fatalf("branch %q was never exercised by the deterministic witnesses", key)
		}
	}
}

func rapidCheckClockCase(tb rapidCronTB, zoneName string, loc *time.Location, expr string, after time.Time, hits map[string]int) {
	tb.Helper()
	rule, err := Parse(expr, 5)
	if err != nil {
		tb.Fatalf("Parse(%q): %v", expr, err)
	}
	gap := rule.Gap()
	runs := rule.NextRuns(after, loc, 6)
	if len(runs) != 6 {
		tb.Fatalf("%q in %s: %d runs", expr, zoneName, len(runs))
	}
	for i, run := range runs {
		if !run.After(after) {
			tb.Fatalf("%q in %s: run %d = %v is not after %v", expr, zoneName, i, run, after)
		}
		if i == 0 {
			continue
		}
		if !run.After(runs[i-1]) {
			tb.Fatalf("%q in %s: run %d = %v did not advance past %v", expr, zoneName, i, run, runs[i-1])
		}
		if wall, prev := WallClock(run, loc), WallClock(runs[i-1], loc); !wall.After(prev) {
			tb.Fatalf("%q in %s: wall clock %v did not advance past %v", expr, zoneName, wall, prev)
		}
		got := run.Sub(runs[i-1])
		if got <= 0 {
			tb.Fatalf("%q in %s: non-positive gap %v", expr, zoneName, got)
		}
		if got < time.Duration(gap)*time.Minute {
			if gap != 24*60 {
				tb.Fatalf("%q in %s: gap %v between %v and %v is below %d minutes",
					expr, zoneName, got, runs[i-1], run, gap)
			}
			// A daily rule still runs once per civil day across a shortened spring-forward day.
			if !rapidCivilDate(run, loc).After(rapidCivilDate(runs[i-1], loc)) {
				tb.Fatalf("%q in %s: daily rule ran twice on civil day %v: %v then %v",
					expr, zoneName, rapidCivilDate(run, loc), runs[i-1], run)
			}
			if hits != nil {
				hits["dst_daily_shortened"]++
				if zoneName == "LordHowe" {
					hits["lord_howe_daily_shortened"]++
				}
			}
		}
	}
	if hits != nil {
		hits[zoneName]++
		if !rapidOffsetStable(after, loc) || !rapidOffsetStable(runs[0], loc) {
			hits["near_transition"]++
		}
	}
}

func TestRapidCronClockChanges(t *testing.T) {
	ny := rapidLoadZone(t, "America/New_York")
	berlin := rapidLoadZone(t, "Europe/Berlin")
	lordHowe := rapidLoadZone(t, "Australia/Lord_Howe")
	troll := rapidLoadZone(t, "Antarctica/Troll")
	utc := func(at time.Time) string { return at.UTC().Format("01-02 15:04Z") }
	utcRuns := func(expr string, after time.Time, loc *time.Location, n int) []string {
		rule, err := Parse(expr, 5)
		if err != nil {
			t.Fatalf("Parse(%q): %v", expr, err)
		}
		var out []string
		for _, at := range rule.NextRuns(after, loc, n) {
			out = append(out, utc(at))
		}
		return out
	}
	check := func(name, expr string, after time.Time, loc *time.Location, want ...string) {
		t.Helper()
		got := utcRuns(expr, after, loc, len(want))
		if !slices.Equal(got, want) {
			t.Fatalf("%s: got %v, want %v", name, got, want)
		}
	}

	// 2026-11-01: 02:00 EDT falls back to 01:00 EST. The repeated hour runs once, on its first pass.
	fall := time.Date(2026, 11, 1, 0, 0, 0, 0, ny)
	check("fall-back 01:30 runs once", "30 1 * * *", fall, ny, "11-01 05:30Z", "11-02 06:30Z")
	check("fall-back every 30m skips the second pass", "*/30 * * * *", fall.Add(45*time.Minute), ny,
		"11-01 05:00Z", "11-01 05:30Z", "11-01 07:00Z", "11-01 07:30Z")
	check("from the second pass", "*/30 * * * *", time.Date(2026, 11, 1, 6, 10, 0, 0, time.UTC), ny, "11-01 07:00Z")

	// 2026-03-08: 02:00 EST springs forward to 03:00 EDT. Skipped times shift by the gap.
	spring := time.Date(2026, 3, 8, 0, 0, 0, 0, ny)
	check("spring-forward 02:30 shifts to 03:30", "30 2 * * *", spring, ny, "03-08 07:30Z", "03-09 06:30Z")
	check("lookback from inside the shifted window", "30 2 * * *", time.Date(2026, 3, 8, 3, 0, 0, 0, ny), ny,
		"03-08 07:30Z", "03-09 06:30Z")
	check("multiple skipped runs", "0,30 2 * * *", spring, ny, "03-08 07:00Z", "03-08 07:30Z", "03-09 06:00Z")
	check("skipped and real runs colliding", "0,30 2,3 * * *", time.Date(2026, 3, 8, 3, 0, 0, 0, ny), ny,
		"03-08 07:30Z", "03-09 06:00Z")
	check("every 30m over spring-forward", "*/30 * * * *", spring.Add(90*time.Minute), ny,
		"03-08 07:00Z", "03-08 07:30Z", "03-08 08:00Z")

	// 30-minute spring-forward: 2026-10-04 02:00 +10:30 -> 02:30 +11:00.
	check("30m spring-forward keeps chronological order", "20,35 2 * * *",
		time.Date(2026, 10, 4, 0, 0, 0, 0, lordHowe), lordHowe, "10-03 15:35Z", "10-03 15:50Z", "10-04 15:20Z")
	// 2-hour spring-forward: 2026-03-29 01:00 +00 -> 03:00 +02.
	check("2h spring-forward keeps chronological order", "0 2,3 * * *",
		time.Date(2026, 3, 29, 0, 0, 0, 0, troll), troll, "03-29 01:00Z", "03-29 02:00Z", "03-30 00:00Z")
	// East of UTC Go picks the second pass of an ambiguous time; the run still takes the first.
	check("Berlin fall-back takes the first pass", "30 2 * * *",
		time.Date(2026, 10, 25, 0, 0, 0, 0, berlin), berlin, "10-25 00:30Z", "10-26 01:30Z")

	hits := map[string]int{}
	zones := []struct {
		name   string
		loc    *time.Location
		anchor time.Time
	}{
		{"NewYork", ny, fall},
		{"Berlin", berlin, time.Date(2026, 10, 25, 0, 0, 0, 0, berlin)},
		{"LordHowe", lordHowe, time.Date(2026, 10, 4, 0, 0, 0, 0, lordHowe)},
		{"Troll", troll, time.Date(2026, 3, 29, 0, 0, 0, 0, troll)},
	}
	expressions := []string{
		"*/30 * * * *", "30 1 * * *", "30 2 * * *", "0,30 2,3 * * *", "20,35 2 * * *", "0 2,3 * * *",
		"*/5 2 * * *",
		// Spring-forward compression regression templates: 30m and 1h jumps, skipped-vs-real
		// interleaving, real-vs-real compression, non-adjacent hours and midnight wraparound.
		"0,20,40 2 * * *", "0,7,14,21,28,35,42,49,56 2 * * *", "0 1,2,3 * * *",
		"0,50 1,3 * * *", "40 1,3 * * *", "0 1,4 * * *", "0 0,2 * * *", "0 */2 * * *",
	}
	// Deterministic witnesses cover every zone, every regression template and the transition window;
	// rapid.Check then explores random zone/expression/offset combinations without relying on hit counts.
	for _, zone := range zones {
		for _, expr := range expressions {
			for _, minutes := range []int{0, 45, 120} {
				rapidCheckClockCase(t, zone.name, zone.loc, expr, zone.anchor.Add(time.Duration(minutes)*time.Minute), hits)
			}
		}
	}
	rapid.Check(t, func(t *rapid.T) {
		zone := zones[rapid.IntRange(0, len(zones)-1).Draw(t, "zone")]
		expr := expressions[rapid.IntRange(0, len(expressions)-1).Draw(t, "expr")]
		after := zone.anchor.Add(time.Duration(rapid.IntRange(0, 180).Draw(t, "minutes")) * time.Minute)
		rapidCheckClockCase(t, zone.name, zone.loc, expr, after, nil)
	})
	for _, key := range []string{"NewYork", "Berlin", "LordHowe", "Troll", "near_transition", "dst_daily_shortened",
		"lord_howe_daily_shortened"} {
		if hits[key] == 0 {
			t.Fatalf("branch %q was never exercised by the deterministic witnesses", key)
		}
	}
}

func rapidCheckInvalidCron(tb rapidCronTB, expr, wantKey string, minGap int) {
	tb.Helper()
	rule, err := Parse(expr, minGap)
	if err == nil {
		tb.Fatalf("Parse(%q, %d) succeeded with %q", expr, minGap, rule.Expr())
	}
	if !rule.IsZero() || rule.Expr() != "" || rule.Gap() != 0 {
		tb.Fatalf("Parse(%q) error returned non-zero Rule: %+v", expr, rule)
	}
	if got := rule.Next(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.UTC); !got.IsZero() {
		tb.Fatalf("zero Rule.Next = %v", got)
	}
	if runs := rule.NextRuns(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.UTC, 3); len(runs) != 0 {
		tb.Fatalf("zero Rule.NextRuns = %v", runs)
	}
	var msg *i18n.Message
	if !errors.As(err, &msg) || msg.Key != "assistant-schedule."+wantKey {
		tb.Fatalf("Parse(%q) error = %v, want assistant-schedule.%s", expr, err, wantKey)
	}
}

func TestRapidCronParseRejectsInvalid(t *testing.T) {
	type badCase struct {
		expr string
		key  string
	}
	cases := []badCase{
		{"", "cron_empty"},
		{"   \t  ", "cron_empty"},
		{"0 9 * *", "cron_fields"},
		{"0 0 9 * * *", "cron_fields"},
		{"61 * * * *", "cron_field"},
		{"-1 * * * *", "cron_field"},
		{"0 24 * * *", "cron_field"},
		{"0 9 0 * *", "cron_field"},
		{"0 9 32 * *", "cron_field"},
		{"0 9 * 0 *", "cron_field"},
		{"0 9 * 13 *", "cron_field"},
		{"0 9 * * 8", "cron_field"},
		{"0 9 * * FUN", "cron_field"},
		{"x 9 * * *", "cron_field"},
		{"0 18-9 * * *", "cron_field"},
		{"*/3 * * * *", "cron_often"},
		{"0-4 * * * *", "cron_often"},
		{"0,58 9,10 * * *", "cron_often"},
		{"@every 5m", "cron_every"},
		{"@EVERY 10m", "cron_every"},
		{"@reboot", "cron_alias"},
		{"@daily 9", "cron_alias"},
		{"TZ=Asia/Tokyo 0 9 * * *", "cron_zone"},
		{"tz=UTC 0 9 * * *", "cron_zone"},
		{"CRON_TZ=UTC 0 9 * * *", "cron_zone"},
		{"0 0 30 2 *", "cron_never"},
		{"0 0 31 4 *", "cron_never"},
	}
	hits := map[string]int{}
	for _, tc := range cases {
		rapidCheckInvalidCron(t, tc.expr, tc.key, 5)
		hits[tc.key]++
	}
	rapid.Check(t, func(t *rapid.T) {
		tc := cases[rapid.IntRange(0, len(cases)-1).Draw(t, "case")]
		fields := strings.Fields(tc.expr)
		expr := tc.expr
		if len(fields) == 0 {
			expr = strings.Repeat(" \t", rapid.IntRange(1, 3).Draw(t, "whitespace"))
		} else {
			sep := rapid.SampledFrom([]string{" ", "  ", "\t", " \t "}).Draw(t, "separator")
			expr = strings.Join(fields, sep)
			if rapid.Bool().Draw(t, "pad") {
				expr = "  " + expr + " \t "
			}
		}
		minGap := rapid.SampledFrom([]int{5, 10, 60}).Draw(t, "min_gap")
		rapidCheckInvalidCron(t, expr, tc.key, minGap)
	})
	for _, key := range []string{"cron_empty", "cron_fields", "cron_field", "cron_often", "cron_every",
		"cron_alias", "cron_zone", "cron_never"} {
		if hits[key] == 0 {
			t.Fatalf("error branch %q was never exercised by the deterministic witnesses", key)
		}
	}
}

// TestRapidCronDSTGapCompressionReproducer pins the fixed spring-forward gap contract (Refs #40625).
//
// The package comment promises that two runs are at least minGap minutes apart, and Parse enforces it with
// Rule.Gap(). Before the fix, skipped wall times on a spring-forward day shifted into real wall times and
// compressed consecutive runs below Gap:
//
//   - Australia/Lord_Howe (30-minute spring-forward at 02:00 on 2026-10-04): "0,20,40 2 * * *" had Gap 20, yet
//     ran 10 minutes apart.
//   - "0,7,14,21,28,35,42,49,56 2 * * *" had Gap 7 and passed Parse(expr, 5), yet ran 2 minutes apart.
//   - "0 1,2,3 * * *" had Gap 60 and passed the page-routine hourly check, yet ran 30 minutes apart.
//
// Rule.Next now keeps the minimum gap around spring-forward transitions; these witnesses assert the bound for
// every consecutive pair, including when queried from inside the shifted window.
func TestRapidCronDSTGapCompressionReproducer(t *testing.T) {
	lordHowe := rapidLoadZone(t, "Australia/Lord_Howe")
	start := time.Date(2026, 10, 4, 0, 0, 0, 0, lordHowe)
	transition := time.Date(2026, 10, 3, 15, 30, 0, 0, time.UTC)
	for _, tc := range []struct {
		expr     string
		gap      int
		minEvery int
	}{
		{"0,20,40 2 * * *", 20, 5},
		{"0,7,14,21,28,35,42,49,56 2 * * *", 7, 5},
		{"0 1,2,3 * * *", 60, 5},
	} {
		rule, err := Parse(tc.expr, tc.minEvery)
		if err != nil {
			t.Fatalf("Parse(%q, %d): %v", tc.expr, tc.minEvery, err)
		}
		if rule.Gap() != tc.gap {
			t.Fatalf("%q: Gap() = %d, want %d", tc.expr, rule.Gap(), tc.gap)
		}
		if _, err := Parse(tc.expr, tc.gap); err != nil {
			t.Fatalf("Parse(%q, %d): %v", tc.expr, tc.gap, err)
		}
		if _, err := Parse(tc.expr, tc.gap+1); err == nil || !strings.Contains(err.Error(), "runs") {
			t.Fatalf("Parse(%q, %d) = %v, want the too-often refusal", tc.expr, tc.gap+1, err)
		}
		for _, after := range []time.Time{start, transition.Add(5 * time.Minute), transition.Add(25 * time.Minute)} {
			runs := rule.NextRuns(after, lordHowe, 8)
			if len(runs) != 8 {
				t.Fatalf("%q: %d runs after %v", tc.expr, len(runs), after)
			}
			for i := 1; i < len(runs); i++ {
				if gap := runs[i].Sub(runs[i-1]); gap < time.Duration(tc.gap)*time.Minute {
					t.Fatalf("%q after %v: gap between %v and %v is %v, below %d minutes",
						tc.expr, after, runs[i-1], runs[i], gap, tc.gap)
				}
				if wall, prev := WallClock(runs[i], lordHowe), WallClock(runs[i-1], lordHowe); !wall.After(prev) {
					t.Fatalf("%q after %v: wall clock %v did not advance past %v", tc.expr, after, wall, prev)
				}
			}
		}
	}
}

// TestRapidCronGapNonAdjacentHoursReproPin pins the fixed Rule.Gap contract (Refs #40625).
//
// Rule.Gap documents "the fewest minutes between two runs" across one 24-hour cycle. Before the fix it
// compared only minute steps within an hour and adjacent hours (including 23 and 0), so non-adjacent
// hours returned 24h even when runs were much closer and Parse accepted an above-real minGap:
//
//   - "0 1,4 * * *": real minimum 180 minutes (01:00 then 04:00).
//   - "0 0,2 * * *": real minimum 120 minutes (00:00 then 02:00).
//
// These witnesses assert Gap() equals the real minimum and Parse(expr, realGap+1) refuses with cron_often.
func TestRapidCronGapNonAdjacentHoursReproPin(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		expr    string
		wantGap int
	}{
		{"0 1,4 * * *", 180},
		{"0 0,2 * * *", 120},
		{"0 */2 * * *", 120},
	} {
		rule, err := Parse(tc.expr, 5)
		if err != nil {
			t.Fatalf("Parse(%q): %v", tc.expr, err)
		}
		if got := rule.Gap(); got != tc.wantGap {
			t.Fatalf("%q: Gap() = %d, want %d", tc.expr, got, tc.wantGap)
		}
		if _, err := Parse(tc.expr, tc.wantGap); err != nil {
			t.Fatalf("Parse(%q, %d): %v", tc.expr, tc.wantGap, err)
		}
		_, err = Parse(tc.expr, tc.wantGap+1)
		var msg *i18n.Message
		if !errors.As(err, &msg) || msg.Key != "assistant-schedule.cron_often" {
			t.Fatalf("Parse(%q, %d) error = %v, want assistant-schedule.cron_often", tc.expr, tc.wantGap+1, err)
		}
		runs := rule.NextRuns(start, time.UTC, 6)
		if len(runs) != 6 {
			t.Fatalf("%q: %d runs", tc.expr, len(runs))
		}
		actual := runs[1].Sub(runs[0])
		for i := 2; i < len(runs); i++ {
			if gap := runs[i].Sub(runs[i-1]); gap < actual {
				actual = gap
			}
		}
		if actual != time.Duration(tc.wantGap)*time.Minute {
			t.Fatalf("%q: actual minimum spacing = %v, want %d minutes", tc.expr, actual, tc.wantGap)
		}
	}
}

func rapidCheckCronText(tb rapidCronTB, spec rapidCronSpec, hits map[string]int) {
	tb.Helper()
	rule, err := Parse(spec.expr, 5)
	if err != nil {
		tb.Fatalf("Parse(%q): %v", spec.expr, err)
	}
	// Vixie wants both days when a star-prefixed step meets a restricted day field; the
	// words would read as either, so Text deliberately returns "".
	dom, dow := rule.fields[2], rule.fields[4]
	plain := func(f string) bool { return f == "*" || f == "?" }
	ambiguous := !plain(dom) && !plain(dow) && (strings.HasPrefix(dom, "*") || strings.HasPrefix(dow, "*"))
	textEn := rule.Text(i18n.En)
	textJa := rule.Text(i18n.Ja)
	if ambiguous {
		if textEn != "" || textJa != "" {
			tb.Fatalf("Text for ambiguous %q = %q / %q, want empty", spec.expr, textEn, textJa)
		}
		if hits != nil {
			hits["ambiguous_empty"]++
		}
		return
	}
	if textEn == "" || textJa == "" {
		tb.Fatalf("Text for %q is empty: en=%q ja=%q", spec.expr, textEn, textJa)
	}
	if hits != nil {
		hits["text"]++
	}
}

func TestRapidCronText(t *testing.T) {
	hits := map[string]int{}
	for _, spec := range rapidCronTemplates() {
		rapidCheckCronText(t, spec, hits)
	}
	rapid.Check(t, func(t *rapid.T) {
		rapidCheckCronText(t, rapidDrawCronSpec(t), nil)
	})
	for _, key := range []string{"text", "ambiguous_empty"} {
		if hits[key] == 0 {
			t.Fatalf("Text branch %q was never exercised by the deterministic witnesses", key)
		}
	}
}
