package transcript

import (
	"fmt"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// A unified diff keeps every line of its hunks, whatever the lines look like (a file's header, a hunk's, a git command),
// and counts what it adds and removes. Past the bound an outcome has, it keeps the first whole lines and says that it is
// cut; the counts stay the whole diff's.
func TestRapidPatchHunksKeepEveryLine(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		headers := rapid.SampledFrom([]string{"", "--- a/x\n+++ b/x\n", "diff --git a/x b/x\nindex 1..2 100644\n--- a/x\n+++ /dev/null\n",
			"Index: x\n===================================================================\n--- x\n+++ x\n"}).Draw(t, "headers")
		var lines []string // of the hunks, their headers in the form an outcome has
		text := strings.Builder{}
		text.WriteString(headers)
		adds, dels, oldAt, newAt := 0, 0, 1, 1
		for range rapid.IntRange(1, 4).Draw(t, "hunks") {
			var body []string
			oldLines, newLines := 0, 0
			for range rapid.IntRange(1, 30).Draw(t, "lines") {
				sign := rapid.SampledFrom([]string{" ", "+", "-"}).Draw(t, "sign")
				line := sign + rapid.OneOf(rapid.SampledFrom([]string{"", "-- a/x", "++ b/x", "@ -1 +1 @@", "@@ -1,2 +1,2 @@", "diff --git a/y b/y", `\ No newline`}),
					rapid.Map(rapid.IntRange(0, 400), func(n int) string { return strings.Repeat("x", n) })).Draw(t, "line")
				if sign != "+" {
					oldLines++
				}
				if sign != "-" {
					newLines++
				}
				switch sign {
				case "+":
					adds++
				case "-":
					dels++
				}
				body = append(body, line)
			}
			if rapid.Bool().Draw(t, "no newline at the end") {
				body = append(body, `\ No newline at end of file`)
			}
			count := func(n int) string {
				if n == 1 && rapid.Bool().Draw(t, "count left out") {
					return ""
				}
				return fmt.Sprintf(",%d", n)
			}
			fmt.Fprintf(&text, "@@ -%d%s +%d%s @@ func f()\n%s\n", oldAt, count(oldLines), newAt, count(newLines), strings.Join(body, "\n"))
			lines = append(append(lines, fmt.Sprintf("@@ -%d,%d +%d,%d @@", oldAt, oldLines, newAt, newLines)), body...)
			oldAt, newAt = oldAt+oldLines+3, newAt+newLines+3
		}
		patch, cut, gotAdds, gotDels := PatchHunks(text.String())
		if gotAdds != adds || gotDels != dels {
			t.Fatalf("+%d -%d, want +%d -%d", gotAdds, gotDels, adds, dels)
		}
		if whole := strings.Join(lines, "\n"); len(whole) <= outcomePatchLen {
			if patch != whole || cut {
				t.Fatalf("cut %v\n got %q\nwant %q", cut, patch, whole)
			}
			return
		}
		got := strings.Split(patch, "\n")
		if !cut || len(patch) > outcomePatchLen || len(got) > len(lines) {
			t.Fatalf("a long diff: cut %v, %d bytes, %d of %d lines", cut, len(patch), len(got), len(lines))
		}
		last := 0 // the last hunk's header counts the lines that are left of it
		for i, line := range got {
			if strings.HasPrefix(line, "@@ -") {
				last = i
			}
		}
		for i, line := range got {
			if line != lines[i] && i != last {
				t.Fatalf("line %d of a cut diff is %q, want %q", i, line, lines[i])
			}
		}
	})
}
