package cronrule

// Hot-path benchmarks for cron rule parsing and next-fire calculation.
// Every benchmark is pure: inputs are built once outside the loop and only
// package-level sinks receive results, so iterations carry no state.

import (
	"testing"
	"time"
)

var (
	rapidCronTimeSink time.Time
	rapidCronRuleSink Rule
	rapidCronRunsSink []time.Time
)

func rapidBenchZone(b *testing.B, name string) *time.Location {
	b.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		b.Fatalf("load %s: %v", name, err)
	}
	return loc
}

func BenchmarkRapidCronNext(b *testing.B) {
	taipei := rapidBenchZone(b, "Asia/Taipei")
	newYork := rapidBenchZone(b, "America/New_York")
	cases := []struct {
		name  string
		expr  string
		after time.Time
		loc   *time.Location
	}{
		{"UTC_daily", "0 9 * * *", time.Date(2026, 11, 11, 8, 0, 0, 0, time.UTC), time.UTC},
		{"Taipei_weekdays", "*/30 9-18 * * 1-5", time.Date(2026, 11, 11, 18, 10, 0, 0, taipei), taipei},
		{"NewYork_spring_forward", "30 2 * * *", time.Date(2026, 3, 8, 0, 0, 0, 0, newYork), newYork},
		{"LeapDay", "0 9 29 2 *", time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.UTC},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			rule, err := Parse(tc.expr, 5)
			if err != nil {
				b.Fatalf("Parse(%q): %v", tc.expr, err)
			}
			rapidCronTimeSink = rule.Next(tc.after, tc.loc) // warm up lazily built package state outside the timed loop
			b.ReportAllocs()
			for b.Loop() {
				rapidCronTimeSink = rule.Next(tc.after, tc.loc)
			}
			if rapidCronTimeSink.IsZero() {
				b.Fatal("Next returned the zero time")
			}
		})
	}
}

func BenchmarkRapidCronParse(b *testing.B) {
	for _, tc := range []struct {
		name string
		expr string
	}{
		{"weekdays", "*/30 9-18 * * 1-5"},
		{"alias", "@daily"},
		{"sunday7", "0 9 * * 7"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			if rule, err := Parse(tc.expr, 5); err != nil {
				b.Fatalf("Parse(%q): %v", tc.expr, err)
			} else {
				rapidCronRuleSink = rule // warm up outside the timed loop
			}
			b.ReportAllocs()
			for b.Loop() {
				rule, err := Parse(tc.expr, 5)
				if err != nil {
					b.Fatalf("Parse(%q): %v", tc.expr, err)
				}
				rapidCronRuleSink = rule
			}
		})
	}
}

func BenchmarkRapidCronNextRuns(b *testing.B) {
	taipei := rapidBenchZone(b, "Asia/Taipei")
	rule, err := Parse("*/30 9-18 * * 1-5", 5)
	if err != nil {
		b.Fatal(err)
	}
	after := time.Date(2026, 11, 11, 18, 10, 0, 0, taipei)
	rapidCronRunsSink = rule.NextRuns(after, taipei, 5) // warm up outside the timed loop
	b.ReportAllocs()
	for b.Loop() {
		rapidCronRunsSink = rule.NextRuns(after, taipei, 5)
	}
	if len(rapidCronRunsSink) != 5 {
		b.Fatalf("NextRuns returned %d runs", len(rapidCronRunsSink))
	}
}
