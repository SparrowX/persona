package transcripttail

import (
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// StandingWords reads a transcript backwards. A chat is drawn turn by turn, forwards, beside what a person following it
// would know, and after each turn the two must agree:
//
//   - what stands is the last thing the agent said or showed in a turn that did not end with NO_REPLY, and when it did;
//     nothing such a quiet turn said on the way counts, whatever its tools gave back;
//   - it is answered exactly when the owner wrote since, to start a turn or into a running one; a scheduled run and
//     another agent's mail answer nothing.
func TestRapidStandingWords(t *testing.T) {
	const (
		run  = "[Orca sent this automation run. No person sent a new message.]\n\nLook at the queue."
		mail = "──── From: Release lead (status) ────\nSubject: The notes\nThey are ready.\n────────────────────────────────────────────────────────────"
	)
	words := rapid.StringMatching(`[A-Z][a-z ]{2,20}[.?]`)
	rapid.Check(t, func(t *rapid.T) {
		c := &chat{codex: rapid.Bool().Draw(t, "codex")}
		type standing struct {
			text     string
			at       time.Time
			answered bool
		}
		var stands standing
		big := rapid.IntRange(0, 9).Draw(t, "a big result") == 0
		for range rapid.IntRange(1, 6).Draw(t, "turns") {
			before, wrote := stands, false // what stood before this turn; whether the owner wrote in it
			message := func(starts bool) {
				sender := rapid.SampledFrom([]string{"owner", "run", "mail"}).Draw(t, "sender")
				text := map[string]string{"owner": "Go on.", "run": run, "mail": mail}[sender]
				switch {
				case starts:
					c.ask(text)
				case c.codex:
					c.event(map[string]any{"type": "item_completed", "item": map[string]any{"type": "UserMessage", "id": "steer", "content": blocks("text", text)}})
				default:
					c.line(map[string]any{"type": "attachment", "attachment": map[string]any{"type": "queued_command", "commandMode": "prompt", "prompt": text}})
				}
				if sender == "owner" {
					stands.answered, wrote = true, true
				}
			}
			message(true)
			for range rapid.IntRange(0, 3).Draw(t, "steps") {
				switch rapid.SampledFrom([]string{"words", "tool", "message"}).Draw(t, "step") {
				case "words":
					text := words.Draw(t, "on the way")
					stands = standing{text: text, at: second(c.say(text))}
				case "tool":
					size := rapid.SampledFrom([]int{0, 40, 9000}).Draw(t, "result")
					if big {
						size, big = standingBlock+rapid.IntRange(-300, 300).Draw(t, "around a block"), false
					}
					c.tool(size)
				case "message":
					message(false)
				}
			}
			switch rapid.SampledFrom([]string{"quiet", "words", "page", "nothing"}).Draw(t, "the turn ends with") {
			case "quiet": // it said nothing to anyone: what stood before it stands, and may have been answered in it
				c.say("NO_REPLY")
				stands = before
				stands.answered = before.answered || wrote
			case "page": // all it shows is a page, which stands by its title
				title := words.Draw(t, "title")
				stands = standing{text: title, at: second(c.say(`::orca-visual{file="page.html" title="` + title + `"}` + rapid.SampledFrom([]string{"", "\nNO_REPLY"}).Draw(t, "marker under the page")))}
			case "words":
				text := words.Draw(t, "answer")
				stands = standing{text: text, at: second(c.say(text + rapid.SampledFrom([]string{"", "\n\nNO_REPLY"}).Draw(t, "marker under it")))}
			}
			got := c.standing()
			if got.Text != stands.text || !got.At.Equal(stands.at) || stands.text != "" && got.Answered != stands.answered {
				t.Fatalf("codex %v: %+v, want %+v, after\n%s", c.codex, got, stands, clipLines(c.b.String()))
			}
		}
	})
}

// The lines read back are the lines read forwards, turned round, whatever the size of a block and wherever the read
// starts and stops.
func TestRapidLinesBack(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		text := strings.Join(rapid.SliceOfN(rapid.StringMatching(`[a-z]{0,9}`), 0, 12).Draw(t, "lines"), "\n")
		end := rapid.IntRange(0, len(text)).Draw(t, "end")
		floor := rapid.IntRange(0, end).Draw(t, "floor")
		var want []string
		start := 0
		for line := range strings.SplitSeq(text[:end], "\n") {
			if line != "" && (floor == 0 || start > floor) { // the line at the floor may have started before it
				want = append(want, line)
			}
			start += len(line) + 1
		}
		slices.Reverse(want)
		stop := rapid.IntRange(0, len(want)).Draw(t, "stop after") // 0: read them all
		if stop > 0 {
			want = want[:stop]
		}
		var got []string
		linesBack(strings.NewReader(text), int64(end), int64(floor), int64(rapid.IntRange(1, 11).Draw(t, "block")), func(line []byte) bool {
			got = append(got, string(line))
			return len(got) != stop
		})
		if !slices.Equal(got, want) {
			t.Fatalf("%q from %d to %d: %q, want %q", text, end, floor, got, want)
		}
	})
}

func clipLines(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if len(l) > 260 {
			lines[i] = l[:200] + "…" + l[len(l)-40:]
		}
	}
	return strings.Join(lines, "\n")
}
