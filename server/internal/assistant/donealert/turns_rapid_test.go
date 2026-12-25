package donealert

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// Settle is the gate of the finished push. Over random turns of one session, with work left running, looks, mutes and
// Persona's own pushes in between, a turn that ended with nothing to say is never pushed, whatever is unseen from before
// it, and it is over all the same: the turn after it is timed from its own start. Said with words, the same turn is
// decided as if there were no such thing.
func TestRapidQuietEndIsNeverPushed(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		quiet, plain := NewTurns(), NewTurns()
		clock := time.Unix(1_800_000_000, 0).UTC()
		later := func(label string) time.Time {
			clock = clock.Add(time.Duration(rapid.IntRange(1, 4000).Draw(t, label)) * time.Second)
			return clock
		}
		for range rapid.IntRange(1, 6).Draw(t, "turns") {
			start := later("starts")
			quiet.Working("k", start)
			plain.Working("k", start)
			if rapid.Bool().Draw(t, "work seen running") {
				quiet.SawBackground("k", clock)
				plain.SawBackground("k", clock)
			}
			left := rapid.Bool().Draw(t, "leaves work running")
			end := later("ends")
			gen, genPlain := quiet.Ended("k", end, left), plain.Ended("k", end, left)
			sess := proto.Session{SessionID: "s", Status: proto.StatusDone, WokeByTask: rapid.Bool().Draw(t, "woken by its work"), Archived: rapid.Bool().Draw(t, "archived")}
			if left && rapid.Bool().Draw(t, "still running") {
				sess.Background = []proto.BackgroundTask{{ID: "b1", Kind: "shell"}}
			}
			seen, muted, pushed := rapid.Bool().Draw(t, "seen"), rapid.Bool().Draw(t, "muted"), rapid.Bool().Draw(t, "pushed itself")
			at := later("looked at")
			said := sess
			want, _ := plain.Settle("k", genPlain, said, seen, muted, pushed, at, time.Hour)
			nothing := rapid.Bool().Draw(t, "nothing to say")
			if nothing {
				sess.SetQuietEnd(true, start.Add(-time.Minute))
			}
			got, _ := quiet.Settle("k", gen, sess, seen, muted, pushed, at, time.Hour)
			if !nothing && got != want {
				t.Fatalf("an ordinary end: %v, want %v", got, want)
			}
			if nothing && got == FinishPush {
				t.Fatalf("pushed a turn with nothing to say: %+v", sess)
			}
			if nothing && want == FinishPush && !quiet.StartOf("k").IsZero() {
				t.Fatalf("the turn is still open after %v", got)
			}
			if want == FinishHold && got != FinishHold {
				t.Fatalf("its work still runs, and it is not held: %v", got)
			}
		}
	})
}
