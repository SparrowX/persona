package agentdelivery

import (
	"context"
	"slices"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Whatever its computer shows from one look to the next, an answer is handed over when its time is up and not before,
// and is called queued only while a busy Agent has it queued.
func TestUnconfirmedAnswerKeepsItsTime(t *testing.T) {
	const text, id = "take the train", "msg-1"
	statuses := []string{proto.StatusWorking, proto.StatusBlocked, proto.StatusIdle, proto.StatusDone, proto.StatusOffline, proto.StatusInterrupted, proto.StatusUnknown}
	rapid.Check(t, func(t *rapid.T) {
		start := time.Unix(1_800_000_000, 0).UTC()
		w, now := decisionWait{Since: start}, start
		listed, outSince, restSince := false, time.Time{}, time.Time{}
		for range rapid.IntRange(1, 80).Draw(t, "looks") {
			now = now.Add(time.Duration(rapid.IntRange(1, 900).Draw(t, "seconds")) * time.Second)
			known := rapid.IntRange(0, 5).Draw(t, "known") != 0
			found := known && rapid.IntRange(0, 5).Draw(t, "found") != 0
			row := proto.Session{Status: rapid.SampledFrom(statuses).Draw(t, "status"), Hierarchy: &proto.SessionHierarchy{}}
			shown := rapid.SampledFrom([]string{"absent", "queued", "held", "withdrawn", "cut", "other cut"}).Draw(t, "shown")
			switch shown {
			case "queued":
				row.Queued = []string{"something else", "[from the owner]  take  the train"}
			case "held":
				row.Queued, row.Hierarchy.QueuedUnconfirmed = []string{"something else", text}, []int{1}
			case "withdrawn":
				row.Hierarchy.WithdrawnQueuedIDs = []wireids.ClientMsgID{id}
			case "cut":
				row.Queued = []string{"take the..."}
			case "other cut":
				row.Queued = []string{"[from the owner] ta…"}
			}
			busy := found && (row.Status == proto.StatusWorking || row.Status == proto.StatusBlocked)
			rest := known && (!found || !busy && row.Status != proto.StatusUnknown)
			next := found && (shown == "queued" || shown == "cut")
			listed = listed || found && shown != "absent" && shown != "other cut"
			if out := listed && !(found && shown == "other cut") && (rest || busy && !next); !out {
				outSince = time.Time{}
			} else if outSince.IsZero() {
				outSince = now
			}
			if !rest {
				restSince = time.Time{}
			} else if restSince.IsZero() {
				restSince = now
			}
			age := now.Sub(start)
			lasts := func(at time.Time) bool { return !at.IsZero() && now.Sub(at) >= confirmSettles }
			due := age >= confirmMost || lasts(outSince) || lasts(restSince) && age >= confirmAtRest
			got, reason, why := w.see(text, id, row, found, known, now)
			if (reason != "") != due || (why != "") != due {
				t.Fatalf("after %s (%s %s, found %v, known %v, out since %s, at rest since %s): handed over %q %q, due %v",
					age, row.Status, shown, found, known, outSince, restSince, reason, why, due)
			}
			want := handbackUnconfirmed
			if lasts(outSince) && found && next {
				want = handbackParked
			} else if lasts(outSince) && found && shown == "held" {
				want = handbackHeld
			}
			if due && reason != want {
				t.Fatalf("handed over as %q with the answer %s at a %s Agent (found %v)", reason, shown, row.Status, found)
			}
			if due {
				return
			}
			r := decisionAnswerReceipt{Delivery: "pending", ProbePhase: proto.SessionDeliveryQueued, Wait: got}
			if want := busy && (next || !listed); r.InQueue() != want {
				t.Fatalf("queued to be taken: %v, want %v (%s %s, listed before %v)", r.InQueue(), want, row.Status, shown, listed)
			}
			w = got
		}
	})
}

// An answer on its way is kept through newer rounds, rounds that are dropped, saves that fail and restarts until it is
// settled, and once. One whose round something else ended is not on its way any more.
func TestReplacedKeepsEveryAnswerOnItsWay(t *testing.T) {
	const task = "todo_1"
	type round struct {
		asked, accepted time.Time // asked zero: no round
		answer          *decisionAnswerReceipt
	}
	rapid.Check(t, func(t *rapid.T) {
		start := time.Now().UTC().Truncate(time.Second)
		var book Replaced
		var cur, saved round
		var savedLeft []decisionAnswerReceipt
		n := 0
		onWay := map[time.Time]bool{}
		save := func(ok bool, next round) bool {
			has := !next.asked.IsZero()
			var left []decisionAnswerReceipt
			if has {
				left = book.Saving(task, next.asked, next.accepted, next.answer)
			}
			if dropped := book.Dropped(func(string) bool { return has }); !has {
				left = dropped[task]
			}
			if ok {
				cur, saved, savedLeft = next, next, slices.Clone(left)
			}
			return ok
		}
		for range rapid.IntRange(1, 50).Draw(t, "steps") {
			ok := rapid.IntRange(0, 4).Draw(t, "saved") != 0
			switch rapid.SampledFrom([]string{"answer", "refused", "relayed", "ended", "round", "drop", "sent", "settle", "restart"}).Draw(t, "step") {
			case "answer":
				if !cur.asked.IsZero() && cur.answer == nil && save(ok, round{cur.asked, start, &decisionAnswerReceipt{Delivery: "pending"}}) {
					onWay[cur.asked] = true
				}
			case "refused":
				if !cur.asked.IsZero() && cur.answer == nil && save(ok, round{cur.asked, start, &decisionAnswerReceipt{Delivery: "blocked"}}) {
					onWay[cur.asked] = true
				}
			case "relayed":
				if !cur.asked.IsZero() && cur.answer == nil && save(ok, round{cur.asked, time.Time{}, &decisionAnswerReceipt{Delivery: Verifying}}) {
					onWay[cur.asked] = true
				}
			case "ended":
				if cur.answer != nil && cur.answer.Delivery == Verifying && save(ok, round{cur.asked, start, cur.answer}) {
					delete(onWay, cur.asked)
				}
			case "round":
				n++
				save(ok, round{asked: start.Add(time.Duration(n) * time.Minute)})
			case "drop":
				save(ok, round{})
			case "sent":
				if cur.answer == nil || cur.answer.Ended(cur.accepted) {
					continue
				}
				r := &decisionAnswerReceipt{Delivery: "sent"}
				if rapid.Bool().Draw(t, "a while ago") {
					r.UpdatedAt = start.Add(-confirmLate)
				} else {
					r.UpdatedAt = time.Now() // a hub that is away has yet to hear of it
				}
				if save(ok, round{cur.asked, start, r}) {
					if onWay[cur.asked] = r.open(); !onWay[cur.asked] {
						delete(onWay, cur.asked)
					}
				}
			case "settle":
				if left := book.Left()[task]; len(left) > 0 && !left[0].DecisionAskedAt.Equal(cur.asked) {
					r := left[0]
					r.Delivery, r.UpdatedAt = "sent", time.Time{}
					book.Set(task, r)
					delete(onWay, r.DecisionAskedAt)
				}
			case "restart":
				save(true, cur)
				book = Replaced{}
				book.Loaded(task, savedLeft)
				if !saved.asked.IsZero() {
					book.Saving(task, saved.asked, saved.accepted, saved.answer)
				}
			}
			save(true, cur)
			got := map[time.Time]bool{}
			for _, r := range book.Left()[task] {
				if got[r.DecisionAskedAt] || !r.open() {
					t.Fatalf("round %s is kept twice, or for nothing: %+v", r.DecisionAskedAt, r)
				}
				got[r.DecisionAskedAt] = true
			}
			if a := cur.answer; a != nil && (a.open() || a.Delivery == "blocked") && !a.Ended(cur.accepted) {
				got[cur.asked] = true
			}
			if len(got) != len(onWay) {
				t.Fatalf("kept %v, still open %v", got, onWay)
			}
			for at := range onWay {
				if !got[at] {
					t.Fatalf("lost the answer of round %s", at)
				}
			}
		}
	})
}

// An answer that waited for a day before answers had a limit is left alone while its task goes on, and does not outlive it.
func TestAnswerFromBeforeTheLimit(t *testing.T) {
	now := time.Now().UTC()
	old := decisionAnswerReceipt{Delivery: "pending", ProbeMachine: "box", ProbeSession: "s1", ProbeID: "msg-1", NeedsReconcile: true,
		ProbePhase: proto.SessionDeliveryUnknown, UpdatedAt: now.Add(-confirmLate), DecisionAskedAt: now.Add(-2 * confirmLate)}
	r := old
	hand, late := r.Follow(context.Background(), func(_ context.Context, _, _ string, _, out any) error {
		out.(*proto.SessionEchoStatus).State = proto.EchoUnknown
		return nil
	}, nil, now, i18n.En)
	if hand != nil || late || r != old {
		t.Fatalf("handed over %v (late %v): %+v", hand, late, r)
	}
	if over := r.Over(nil); over.open() || !over.DecisionAskedAt.Equal(old.DecisionAskedAt) {
		t.Fatalf("kept after its task: %+v", over)
	}
}

// The answer of an ended round is never sent again, and only one its Agent was seen to have ends without a word.
func TestFollowEndsNoAnswerInSilence(t *testing.T) {
	now := time.Now().UTC()
	probe := func(r decisionAnswerReceipt) decisionAnswerReceipt {
		r.ProbeMachine, r.ProbeSession, r.ProbeID, r.NeedsReconcile = "box", "s1", "msg-1", true
		return r
	}
	pending := decisionAnswerReceipt{Delivery: "pending", RelayText: "take the train", UpdatedAt: now.Add(-time.Minute), Wait: decisionWait{Since: now}}
	phase := func(p proto.SessionDeliveryState) decisionAnswerReceipt {
		r := probe(pending)
		r.ProbePhase = p
		return r
	}
	uncertain := pending
	uncertain.NeedsReconcile = true
	busy := []proto.Session{{MachineID: "box", SessionID: "s1", Status: proto.StatusWorking}}
	for _, tc := range []struct {
		name string
		r    decisionAnswerReceipt
		echo proto.SessionEchoState
		text string // the message to the supervisor; "": none
		left string // the delivery afterwards
	}{
		{"no recipient was chosen", pending, proto.EchoUnknown, "decision_not_delivered", "none"},
		{"prepared", phase(proto.SessionDeliveryPrepared), proto.EchoUnknown, "decision_not_delivered", "none"},
		{"not sent", phase(proto.SessionDeliveryNotSent), proto.EchoUnknown, "decision_not_delivered", "none"},
		{"known not to have arrived", phase(proto.SessionDeliveryUnknown), proto.EchoKnownUnseen, "decision_not_delivered", "none"},
		{"may have been sent to nobody known", uncertain, proto.EchoUnknown, "", "pending"},
		{"queued", phase(proto.SessionDeliveryQueued), proto.EchoUnknown, "", "pending"},
		{"queued and arrived", phase(proto.SessionDeliveryQueued), proto.EchoSeen, "", "sent"},
		{"already confirmed", phase(proto.SessionDeliveryDelivered), proto.EchoUnknown, "", "sent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := tc.r
			hand, late := r.Follow(context.Background(), func(_ context.Context, _, method string, _, out any) error {
				if method != proto.MethodSessionEchoStatus {
					t.Errorf("called %s", method)
				}
				out.(*proto.SessionEchoStatus).State = tc.echo
				return nil
			}, busy, now, i18n.En)
			if over := r.Over(hand); (over.Delivery == "blocked") != (tc.text != "") || tc.text == "" && over != r {
				t.Fatalf("once its task finished: %+v", over) // each of these is known not to have arrived, or goes on
			}
			if settled := tc.left != "pending"; r.UpdatedAt.Equal(now) != settled { // the hub hears of it from then on
				t.Fatalf("settled %v, at %s", settled, r.UpdatedAt)
			}
			if late || r.Delivery != tc.left || (hand != nil) != (tc.text != "") || hand != nil && HandoffText(hand) != "assistant-reports."+tc.text {
				t.Fatalf("handed over %v (late %v), now %+v", hand, late, r)
			}
		})
	}
}
