package transcript

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
)

// What a runtime bridge that keeps its own record of a call reads with (Orca's journal, docs/integrations/orca.md
// "Structured sessions"), so a result of its chats is cut, counted and worded as one of a transcript is.

// LightOutput is LightItem for a tool's output the runtime had cut itself: total is the whole output's size in bytes,
// which the note at its end names, also where what is left of it would fit a page.
func LightOutput(it proto.Item, total int) proto.Item {
	if total <= len(it.Text) {
		return LightItem(it)
	}
	limit, note := pageTextLimit(it)
	end := len(it.Text)
	if end > limit {
		end = pageCut(it.Text, limit)
	}
	it.Text, it.FullSize = it.Text[:end]+fmt.Sprintf(note, total), total
	return it
}

// FullItem is an item as "View full text" shows it: its text whole, up to what a transcript's reader keeps of one.
func FullItem(it proto.Item) proto.Item {
	it.Text = clip(it.Text)
	return it
}

// TaskNotice is the notice of a background task a runtime keeps in its own record, as a transcript's task notification
// becomes one: n's title cut to a line (the whole of it is the detail when n has none) and the line the hub words in the
// reader's language from n's kind and status.
func TaskNotice(n proto.TaskNote) proto.Item {
	title := strings.TrimSpace(n.Title)
	if n.Title = oneLine(title, noteTitleLen); n.Detail == "" && n.Title != title {
		n.Detail = title
	}
	n.Detail = clip(n.Detail)
	return proto.Item{Role: "system", Kind: proto.KindNotice, Text: noteText(&n), Task: &n}
}

// OutputTail is the end of a tool's whole output (ToolOutcome.Tail), "" when a page carries all of it.
func OutputTail(text string) string { return outputTail(text) }

// PatchHunks is a unified diff of one file as an outcome carries it (ToolOutcome.Patch): its hunks without the file's
// headers, at most outcomePatchLen bytes of whole lines (cut past that), and the lines all of diff adds and removes.
func PatchHunks(diff string) (patch string, cut bool, adds, dels int) {
	return claudePatch(unifiedHunks(diff))
}

var unifiedHunkRe = lazyre.New(`^@@+ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// unifiedHunks reads the hunks of a unified diff. A hunk's header says how many lines it has, so a removed line that
// looks like a file's header ("--- x") is still one of its lines.
func unifiedHunks(diff string) []claudeHunk {
	var hunks []claudeHunk
	oldLeft, newLeft := 0, 0
	for _, line := range strings.Split(diff, "\n") {
		if n := len(hunks); n > 0 && (oldLeft > 0 || newLeft > 0 || strings.HasPrefix(line, `\`)) {
			switch {
			case strings.HasPrefix(line, "+"):
				newLeft--
			case strings.HasPrefix(line, "-"):
				oldLeft--
			case strings.HasPrefix(line, `\`): // "\ No newline at end of file" counts for neither side
			default:
				oldLeft, newLeft = oldLeft-1, newLeft-1
			}
			hunks[n-1].Lines = append(hunks[n-1].Lines, line)
			continue
		}
		m := unifiedHunkRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		h := claudeHunk{OldStart: hunkNumber(m[1]), OldLines: hunkNumber(m[2]), NewStart: hunkNumber(m[3]), NewLines: hunkNumber(m[4])}
		hunks, oldLeft, newLeft = append(hunks, h), h.OldLines, h.NewLines
	}
	return hunks
}

// hunkNumber is a number of a hunk's header; a count left out is 1.
func hunkNumber(s string) int {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 1
	}
	return n
}
