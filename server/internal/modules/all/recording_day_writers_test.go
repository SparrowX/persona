//go:build !persona_without_recording && !persona_core_only

package all_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	"github.com/nwverse/persona/server/extensions/recording/materialalgo"
	matwire "github.com/nwverse/persona/server/extensions/recording/materialalgo/wire"
	"github.com/nwverse/persona/server/extensions/recording/summarywriter"
	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

type dayOutcome int

const (
	dayAnswers dayOutcome = iota
	dayRunsOut
	dayUnreadable
)

// daySide is what one writer asked and told. Both sides' models answer the same question the same way; fails says how
// the next calls end, and lost which of the next notices reach only the first channel, or none.
type daySide struct {
	asked, told []string
	fails       []dayOutcome
	lost        []int
}

var dayChannels = []string{"app", "room"}

// tell is a notice of version at now for the channels that did not take it yet: those that take it.
func (m *daySide) tell(now time.Time, version int, took []string) ([]string, error) {
	left := slices.DeleteFunc(slices.Clone(dayChannels), func(c string) bool { return slices.Contains(took, c) })
	m.told = append(m.told, fmt.Sprintf("%s version %d to %v", now.Format("02 15:04"), version, left))
	if len(m.lost) > 0 {
		reached := m.lost[0]
		if m.lost = m.lost[1:]; reached < len(left) {
			return left[:reached], errors.New("a channel is away")
		}
	}
	return left, nil
}

func (m *daySide) answer(system, user string) (string, dayOutcome) {
	m.asked = append(m.asked, system+"\n----\n"+user)
	if len(m.fails) > 0 {
		how := m.fails[0]
		if m.fails = m.fails[1:]; how != dayAnswers {
			return "", how
		}
	}
	line := "1"
	if at := dayLine.FindStringSubmatch(user); at != nil {
		line = at[1]
	}
	entry := fmt.Sprintf(`[{"from_line":%[1]s,"to_line":%[1]s,"kind":"meeting","title":"Review","points":[{"text":"The cap stays","line":%[1]s}]}]`, line)
	action := fmt.Sprintf(`[{"who":"Ada","what":"Send the plan","line":%s}]`, line)
	return `{"summary":"Reviewed the cap.","entries":` + entry + `,"timeline":` + entry + `,"actions":` + action + `}`, dayAnswers
}

type previousSide struct{ *daySide }

func (m previousSide) JSONMax(_ context.Context, system, user string, _ int, out any) error {
	switch reply, how := m.answer(system, user); how {
	case dayRunsOut:
		return context.DeadlineExceeded
	case dayUnreadable:
		return ai.ErrNoObject
	default:
		return json.Unmarshal([]byte(reply), out)
	}
}

type extensionSide struct{ *daySide }

func (m extensionSide) CompleteJSON(_ context.Context, _, system, user string, _ int) ([]byte, error) {
	switch reply, how := m.answer(system, user); how {
	case dayRunsOut:
		return nil, summarywriter.ErrModelTimeout
	case dayUnreadable:
		return nil, summarywriter.ErrModelNoObject
	default:
		return []byte(reply), nil
	}
}

// An all-day recording's recap by the previous writer and by the extension (docs/assistant/day-recap.md "How the hub
// writes the recap"): for any day of talk, silence, text the owner erases, requests, answers and notices that fail, and
// restarts, both ask the model the same questions at the same rounds, keep the same notes and tries, and tell the same
// notice at the same time.
func TestDayRecapSameAsThePreviousWriterProperty(t *testing.T) {
	const id = cutoverReplayID
	rapid.Check(t, func(rt *rapid.T) {
		start := dayClock // 08:00 in goldenZone
		now := start
		clock := func() time.Time { return now }
		open := func(dir string) *kb.Engine {
			e := openCutoverEngine(t, dir)
			if _, err := e.Store.Rezone(goldenZone); err != nil {
				rt.Fatal(err)
			}
			e.SetClock(clock)
			return e
		}
		oldDir, newDir := t.TempDir(), t.TempDir()
		before, after := &daySide{}, &daySide{}

		var old *testEngine
		openOld := func() {
			old = newTestEngine(open(oldDir))
			old.SetClock(clock)
			old.Model = previousSide{before}
			old.DayRecapClock = func() (int, int) { return 21, 45 }
			old.OnWritten(nil, func(_ context.Context, r recordingwire.Recording, d recordingwire.DayRecap) ([]string, error) {
				return before.tell(now, d.Version, r.RecapPushTook)
			})
		}
		openOld()
		newEngine := open(newDir)
		program := recordingProgram(t, newEngine, extensionSide{after}, clock)
		var docs *docwriter.Service
		var ext *summarywriter.Service
		openNew := func() {
			docs, ext = program(summarywriter.WithPushChannels(dayChannels...),
				summarywriter.WithOwnerFrom(func() summarywriter.Owner {
					return summarywriter.Owner{Zone: goldenZone, Name: old.RecordingCore().WritingOwner("zh-Hans").Name, Language: "zh-Hans", Evening: "21:45"}
				}),
				summarywriter.WithNotifier(summarywriter.Notifier{OnDayRecapWritten: func(_ context.Context, ev summarywriter.DayRecapWrittenEvent) ([]string, error) {
					took := slices.DeleteFunc(slices.Clone(dayChannels), func(c string) bool { return slices.Contains(ev.PendingChannels, c) })
					return after.tell(now, ev.Version, took)
				}}))
		}
		openNew()

		var all []kbwire.RecordingSegment // everything said, as the phone has it
		var gaps []recordingwire.CoverageGap
		revision, base, next, sentTo := int64(0), int64(0), 0, 0
		complete := false
		coverage := func() float64 { return now.Sub(start).Seconds() }
		put := func() {
			revision++
			base = revision
			u := recordingwire.RecordingUpload{Revision: revision, StartedAt: start, Duration: coverage(), Language: "zh-CN", Device: "phone", Kind: recordingwire.RecordingDay,
				Day: "2026-11-11", TZ: "Asia/Shanghai", Part: 1, Segments: slices.Clone(all), Complete: complete, Coverage: &recordingwire.RecordingCoverage{To: coverage(), Gaps: slices.Clone(gaps)}}
			up := candidateUpload(u)
			up.Day, up.TZ, up.Part = u.Day, u.TZ, u.Part
			up.Coverage = &matwire.Coverage{To: u.Coverage.To}
			for _, g := range gaps {
				up.Coverage.Gaps = append(up.Coverage.Gaps, matwire.Gap{From: g.From, To: g.To, Reason: string(g.Reason)})
			}
			if _, err := old.PutRecording(id, u, now); err != nil {
				rt.Fatalf("the previous writer: %v", err)
			}
			if _, err := docs.PutRecording(context.Background(), docwriter.PutRecordingRequest{ID: id, Upload: up, Duration: u.Duration, Complete: complete}); err != nil {
				rt.Fatalf("the extension: %v", err)
			}
			next, sentTo = len(all), len(all)
		}
		add := func(done bool) {
			revision++
			from, to := next, coverage()
			fresh := slices.Clone(all[sentTo:])
			a := recordingwire.RecordingAppend{Base: base, Revision: revision, From: &from, Segments: fresh, Duration: &to, Coverage: &recordingwire.RecordingCoverage{To: to, Gaps: slices.Clone(gaps)}}
			b := materialalgo.Append{Base: base, Revision: revision, From: &from, Duration: &to, Coverage: &matwire.Coverage{To: to}}
			for _, g := range gaps {
				b.Coverage.Gaps = append(b.Coverage.Gaps, matwire.Gap{From: g.From, To: g.To, Reason: string(g.Reason)})
			}
			for _, sg := range fresh {
				b.Segments = append(b.Segments, materialalgo.Segment{Start: sg.Start, End: sg.End, Text: sg.Text})
			}
			if done {
				a.Complete = &done
			}
			if _, err := old.AppendRecording(id, a); err != nil {
				rt.Fatalf("the previous writer: %v", err)
			}
			if _, err := docs.AppendDay(context.Background(), docwriter.AppendDayRequest{ID: id, Append: b, StartedAt: start, Complete: done}); err != nil {
				rt.Fatalf("the extension: %v", err)
			}
			next, sentTo = next+len(fresh), len(all)
		}
		said := 0
		talk := func() {
			for range rapid.IntRange(1, 3).Draw(rt, "sentences") {
				said++
				all = append(all, kbwire.RecordingSegment{Start: coverage() - 30, End: coverage() - 20, Text: fmt.Sprintf("Ada spoke about item %d of the plan", said)})
				now = now.Add(time.Minute)
			}
		}
		now = now.Add(time.Minute)
		talk()
		put()

		same := func(step string) {
			if !slices.Equal(before.asked, after.asked) {
				n := 0
				for n < len(before.asked) && n < len(after.asked) && before.asked[n] == after.asked[n] {
					n++
				}
				rt.Fatalf("%s at %s: question %d differs (%d and %d asked)%s", step, now.Format("02 15:04"), n+1, len(before.asked), len(after.asked), dayDiffer(before.asked[n:], after.asked[n:]))
			}
			if !slices.Equal(before.told, after.told) {
				rt.Fatalf("%s at %s: the previous writer told %q, the extension %q", step, now.Format("02 15:04"), before.told, after.told)
			}
			for _, file := range []string{"meta.json", "recap_notes.json", "recap.json", "recap.md", "summary.md"} {
				a, b := dayFile(t, old.Engine, id, file), dayFile(t, newEngine, id, file)
				if a != b {
					rt.Fatalf("%s at %s: %s\nprevious:  %s\nextension: %s", step, now.Format("02 15:04"), file, a, b)
				}
			}
		}
		compare := func(name string) {
			old.WriteDayRecaps(context.Background(), 1)
			_, _ = ext.WriteDayRecaps(context.Background(), 1)
			same(name)
		}
		round := func(times int) {
			for range times {
				now = now.Add(2 * time.Minute)
				fails := rapid.SliceOfN(rapid.SampledFrom([]dayOutcome{dayAnswers, dayAnswers, dayRunsOut, dayUnreadable}), 0, 3).Draw(rt, "calls")
				before.fails, after.fails = slices.Clone(fails), slices.Clone(fails)
				lost := rapid.SliceOfN(rapid.IntRange(0, 3), 0, 2).Draw(rt, "notices")
				before.lost, after.lost = slices.Clone(lost), slices.Clone(lost)
				compare("round")
				before.fails, after.fails, before.lost, after.lost = nil, nil, nil, nil
			}
		}
		for range rapid.IntRange(3, 30).Draw(rt, "steps") {
			switch step := rapid.SampledFrom([]string{"talk", "talk", "talk", "round", "round", "hours", "erase", "ask", "restart", "complete", "lost notices", "slow model"}).Draw(rt, "step"); step {
			case "talk":
				if complete || now.Sub(start) > 15*time.Hour {
					continue
				}
				now = now.Add(time.Duration(rapid.IntRange(1, 50).Draw(rt, "minutes")) * time.Minute)
				talk()
				add(false)
				round(1)
			case "round":
				round(rapid.IntRange(1, 4).Draw(rt, "rounds"))
			case "hours":
				now = now.Add(time.Duration(rapid.IntRange(1, 9).Draw(rt, "hours")) * time.Hour)
				round(2)
			case "erase":
				if len(all) < 2 || now.Sub(start) > 15*time.Hour {
					continue
				}
				i := rapid.IntRange(0, len(all)-1).Draw(rt, "from")
				j := rapid.IntRange(i, min(i+4, len(all)-1)).Draw(rt, "to")
				gaps = append(gaps, recordingwire.CoverageGap{From: all[i].Start, To: all[j].End, Reason: recordingwire.GapErased})
				all = slices.Delete(all, i, j+1)
				put()
				same("erase")
				round(1)
			case "ask":
				errOld, errNew := old.AskMinutes(id), ext.ArmDayRecap(context.Background(), id)
				if (errOld == nil) != (errNew == nil) {
					rt.Fatalf("asked: %v and %v", errOld, errNew)
				}
				round(1)
			case "lost notices": // every try fails for up to 27 hours, each of them saved
				for range rapid.IntRange(1, 80).Draw(rt, "20 minutes") {
					now = now.Add(20 * time.Minute)
					before.lost, after.lost = []int{0}, []int{0}
					compare("a lost notice")
				}
				before.lost, after.lost = nil, nil
			case "slow model": // no call comes back in time
				for range rapid.IntRange(1, 6).Draw(rt, "late") {
					now = now.Add(20 * time.Minute)
					before.fails, after.fails = slices.Repeat([]dayOutcome{dayRunsOut}, 9), slices.Repeat([]dayOutcome{dayRunsOut}, 9)
					compare("a slow model")
				}
				before.fails, after.fails = nil, nil
			case "restart": // a new process may take its last save for an upload: the cutoff waits half an hour from there
				now = now.Add(31 * time.Minute)
				openOld()
				openNew()
				round(1)
			case "complete":
				if !complete && now.Sub(start) < 15*time.Hour {
					complete = true
					add(true)
					round(1)
				}
			}
		}
		for range rapid.IntRange(1, 4).Draw(rt, "days after") {
			now = now.Add(23 * time.Hour)
			round(2)
		}
	})
}

// dayDiffer shows the lines in which the first of each side's questions differ.
func dayDiffer(before, after []string) (out string) {
	first := func(asked []string) []string {
		if len(asked) == 0 {
			return []string{"(nothing asked)"}
		}
		return strings.Split(asked[0], "\n")
	}
	a, b := first(before), first(after)
	for _, l := range a {
		if !slices.Contains(b, l) {
			out += "\n  previous:  " + l
		}
	}
	for _, l := range b {
		if !slices.Contains(a, l) {
			out += "\n  extension: " + l
		}
	}
	return out
}

// dayFile is a file of recording id as far as the recap goes, in one form for both writers: "" for none, without the
// moments of saving and the numbers each writer counts its own way.
func dayFile(t *testing.T, e *kb.Engine, id, file string) string {
	raw, err := os.ReadFile(e.Store.Path(kb.KindRecording, id, file))
	if err != nil || file == "recap.md" || file == "summary.md" {
		return string(raw)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	out := map[string]any{}
	switch file {
	case "meta.json":
		for _, k := range []string{"recap_state", "recap_version", "recap_final", "recap_asks", "recap_due", "recap_evening", "recap_complete", "recap_cutoff",
			"recap_noted_text", "recap_text", "recap_push", "recap_pushed", "recap_push_failed", "recap_push_tries", "recap_push_at", "recap_wait", "base", "next", "complete", "text_rev", "chars"} {
			if v, ok := doc[k]; ok && v != false && v != "" {
				out[k] = v
			}
		}
	default:
		out = doc
		delete(out, "generated_at")
		if chunks, ok := out["chunks"].([]any); ok && len(chunks) == 0 {
			return "" // a file of no notes is none
		}
		if file == "recap_notes.json" {
			delete(out, "base")
		}
	}
	text, _ := json.Marshal(out)
	return string(text)
}
