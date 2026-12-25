package taskapp

import (
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// AnswerStands decides whether the end of a turn is one the task ledger has already dealt with. A task's agent lives
// through random turns, some with an answer and some with nothing to say, of which the manager takes up some and misses
// others (it was away, or the next turn came first). What it has dealt with is kept beside the ledger as a fact:
//
//   - a turn with an answer is always new;
//   - one with nothing to say is new exactly while the last answer was not taken up: that answer is then still owed its
//     receipt and judgment, and otherwise has them;
//   - another agent's entry never stands for this one's.
func TestRapidAnswerStands(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		clock := time.Unix(1_800_000_000, 0).UTC()
		row := proto.Session{MachineID: "box", SessionID: "s1", Status: proto.StatusDone}
		var seen time.Time // the ledger's entry: the row's time when it was taken up
		var said time.Time // when the agent last answered
		dealt, entry := false, false
		for n := range rapid.IntRange(1, 10).Draw(t, "turns") {
			clock = clock.Add(time.Duration(rapid.IntRange(1, 100_000).Draw(t, "ms later")) * time.Millisecond)
			quiet := !said.IsZero() && rapid.Bool().Draw(t, "nothing to say")
			reply := proto.Item{ID: fmt.Sprintf("%d#1", n), Role: "assistant", Kind: proto.KindText, Text: "Done.", TS: clock, CodexHeartbeatQuiet: quiet}
			items := []proto.Item{{ID: fmt.Sprintf("%d#0", n), Role: "user", Kind: proto.KindText, Text: "Go on.", TS: clock}}
			if quiet && rapid.Bool().Draw(t, "said something on the way") {
				items = append(items, proto.Item{ID: "way", Role: "assistant", Kind: proto.KindText, Text: "Looking.", TS: clock})
			}
			items = append(items, reply)
			if !quiet {
				said, dealt = clock, false
			}
			row.UpdatedAt = clock.Add(time.Duration(rapid.IntRange(0, 900).Draw(t, "ms to the end")) * time.Millisecond)
			row.SetQuietEnd(quiet, said)
			stands := AnswerStands("box", "s1", seen, row, items)
			if !entry {
				stands = false // the caller has no entry to ask about
			}
			if want := quiet && dealt; stands != want {
				t.Fatalf("turn %d: stands %v, want %v (answered %v, entry of %v)", n, stands, want, said, seen)
			}
			if AnswerStands("box", "s2", seen, row, items) || AnswerStands("mac", "s1", seen, row, items) {
				t.Fatal("another agent's entry stands for this one's answer")
			}
			if rapid.Bool().Draw(t, "taken up") {
				seen, dealt, entry = row.UpdatedAt, true, true
			}
			clock = row.UpdatedAt
		}
	})
}
