package channelpace

import (
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
)

func directRun(id, chat string) *channel.Run {
	return &channel.Run{ID: id, Channel: "x", MachineID: "m", SessionID: "s", ReplyTo: id, MsgIDs: []string{"x-" + id},
		Ext: map[string]string{"chat_id": chat, "chat_kind": "direct", "reply_scope": "message:" + id}}
}

func TestSharedTurn(t *testing.T) {
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	asked := directRun("a", "1")
	asked.Again = now
	neutral := i18n.T("en", "assistant-channels_runs.mixed_unanswered")
	for _, tc := range []struct {
		name    string
		run     *channel.Run
		others  []*channel.Run
		unended bool
		since   time.Duration
		end     channel.End
		replied string
		want    string
		quiet   bool
	}{
		{name: "asks once", run: directRun("a", "1"), want: "ask"},
		{name: "asked already", run: asked, want: "close"},
		{name: "another ask first", run: directRun("b", "2"), others: []*channel.Run{asked}, want: "queued"},
		{name: "still writing", run: directRun("a", "1"), unended: true, want: "settle"},
		{name: "written long ago", run: directRun("a", "1"), unended: true, since: channel.AnswerSettle, want: "ask"},
		{name: "stopped", run: directRun("a", "1"), end: channel.EndStopped, want: "close"},
		{name: "replied by tool", run: directRun("a", "1"), replied: "a", want: "close", quiet: true},
		{name: "another request replied by tool", run: directRun("a", "1"), replied: "b", want: "ask"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var l Ledger
			if tc.replied != "" {
				l.NoteReplied("x", tc.replied, now)
			}
			unsettled := now.Add(-tc.since)
			res := &channel.Result{Answer: "words for two chats", Mixed: true, End: tc.end}
			settle, queued, ask := l.SharedTurn(tc.run, append(tc.others, tc.run), channel.Reading{Mixed: true, Words: !tc.unended}, res, channel.Look{Now: now, Lang: "en"}, &unsettled)
			got := map[[3]bool]string{{}: "close", {true, false, false}: "settle", {false, true, false}: "queued", {false, false, true}: "ask"}[[3]bool{settle, queued, ask}]
			if got != tc.want || res.Quiet != tc.quiet || !tc.quiet && res.Answer != neutral || tc.quiet && res.Answer != "" {
				t.Fatalf("step %q, want %q; result %+v", got, tc.want, res)
			}
		})
	}
}

// A request answered or recalled a moment ago is still known as a follow-up of its chat, never of another one.
func TestRelateRemembersFinishedRequests(t *testing.T) {
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	var l Ledger
	l.NoteRequests(directRun("a1", "1"), now)
	l.NoteRequests(directRun("b1", "2"), now)
	l.NoteRequests(directRun("a2", "1"), now, "x-recalled")
	r := directRun("a3", "1")
	l.Relate(r, []*channel.Run{r, directRun("a4", "1"), directRun("b2", "2")})
	if want := []string{"x-a4", "x-a1", "x-recalled"}; !slices.Equal(r.RelatedIDs, want) {
		t.Fatalf("related %v, want %v", r.RelatedIDs, want)
	}
	l.NoteRequests(directRun("a5", "1"), now.Add(channel.RunMost+time.Second))
	if l.Relate(r, nil); !slices.Equal(r.RelatedIDs, []string{"x-a5"}) {
		t.Fatalf("old marks kept: %v", r.RelatedIDs)
	}
}

// Whatever order runs of two conversations claim, fail, get asked and finish in, one conversation never has two asks
// under way, and a conversation nobody is asking in can always be claimed.
func TestOneAskAtATimeProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		var l Ledger
		var book sync.Mutex
		var runs []*channel.Run
		for i := range 6 {
			r := directRun(strconv.Itoa(i), strconv.Itoa(i%3))
			r.SessionID = "s" + strconv.Itoa(i%2)
			runs = append(runs, r)
		}
		sending := map[*channel.Run]bool{}
		busy := func(r *channel.Run) bool {
			return slices.ContainsFunc(runs, func(o *channel.Run) bool { return o != r && o.SessionID == r.SessionID && (sending[o] || o.Asked()) })
		}
		for range rapid.IntRange(1, 40).Draw(t, "steps") {
			if len(runs) == 0 {
				return
			}
			r := rapid.SampledFrom(runs).Draw(t, "run")
			switch {
			case sending[r]: // the send ended
				if rapid.Bool().Draw(t, "sent") {
					r.Again = time.Unix(1, 0)
				}
				l.ReleaseAsk(r, &book)
				delete(sending, r)
			case r.Asked(): // answered
				runs = slices.DeleteFunc(slices.Clone(runs), func(o *channel.Run) bool { return o == r })
			default:
				want := !busy(r)
				if got := l.ClaimAsk(r, runs); got != want {
					t.Fatalf("claim by %s = %v, want %v", r.ID, got, want)
				}
				if want {
					sending[r] = true
				}
			}
		}
	})
}
