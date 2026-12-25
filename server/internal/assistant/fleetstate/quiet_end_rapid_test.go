package fleetstate_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// The read state of a chat its runtime keeps a read state of too (#41291), whose agent often has nothing to say
// (#41190). A chat lives through random answers, turns with nothing to say, looks in either app and reminders set in the
// runtime; its row is made as the node lists it. What the owner still has to read is kept beside it as they would tell
// it, in facts and not in times:
//
//   - the row is Unread exactly while an answer was read in neither app, or the owner asked to be reminded of the turn
//     that ended last and it had something to say;
//   - a turn with nothing to say never makes a chat Unread that was not, whatever was read where before it, and no
//     reminder set on it does.
func TestRapidReadStateAcrossQuietEnds(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		clock := time.Unix(1_800_000_000, 0).UTC()
		var said, ended, seen time.Time                 // the last answer, the last turn's end, the last look in Persona
		var ack, readTo, reminder time.Time             // the runtime's marks: read up to here, now and ever; the end of the turn to be reminded of
		quiet := false                                  // the last turn had nothing to say
		answered, read, reminded := false, false, false // there is an answer; the owner read it somewhere; they asked to be reminded of the last turn
		state := func() string {
			s := proto.Session{SourceKind: proto.SourceRuntime, Status: proto.StatusDone, UpdatedAt: ended}
			if ended.IsZero() || !ack.Before(ended) {
				s.Status = proto.StatusIdle // no turn yet, or read in the runtime
			} else {
				s.Hierarchy = &proto.SessionHierarchy{RuntimeReadTurn: ended.String(), RuntimeMarkedUnread: reminder.Equal(ended), RuntimeReadAt: readTo}
			}
			if quiet {
				s.SetQuietEnd(true, said)
			}
			return fleetstate.AgentState(s, seen)
		}
		readThere := func() {
			ack, readTo, reminder, reminded = ended, ended, time.Time{}, false
		}
		story := ""
		for range rapid.IntRange(1, 12).Draw(t, "events") {
			clock = clock.Add(time.Duration(rapid.IntRange(4_000, 4_000_000).Draw(t, "ms later")) * time.Millisecond)
			before := state()
			event := rapid.SampledFrom([]string{"answer", "nothing to say", "nothing to say", "read here", "read there", "remind me"}).Draw(t, "event")
			if ended.IsZero() && event != "answer" && event != "nothing to say" {
				continue
			}
			story += fmt.Sprintf("%s, %s\n", clock.Format(time.TimeOnly), event)
			switch event {
			case "answer":
				said, ended, quiet = clock, clock.Add(time.Duration(rapid.IntRange(0, 1500).Draw(t, "ms to the end"))*time.Millisecond), false
				answered, read, reminded = true, false, false
			case "nothing to say":
				ended, quiet, reminded = clock, true, false // a reminder is for its turn, and goes with it
			case "read here":
				seen, read = clock, true
				if rapid.Bool().Draw(t, "the runtime is told") { // until it is, a reminder set there stands
					readThere()
				}
			case "read there":
				read = true
				readThere()
			case "remind me": // the runtime takes its read mark away
				ack, reminder, reminded = time.Time{}, ended, true
			}
			want := proto.StateIdle
			if answered && !read || reminded && !quiet {
				want = proto.StateUnread
			}
			got := state()
			if got != want {
				t.Fatalf("%s, want %s after\n%s", got, want, story)
			}
			if event == "nothing to say" && before != proto.StateUnread && got == proto.StateUnread {
				t.Fatalf("a turn with nothing to say made it unread:\n%s", story)
			}
		}
	})
}
