package transcript

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func openRewindFixture(t *testing.T, name string) (*File, string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "rewind", name))
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "conversation.jsonl")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return openRewound(t, p), p
}

func openRewound(t *testing.T, path string) *File {
	t.Helper()
	f := NewFile(path)
	if _, _, err := f.RefreshSpan(); err != nil {
		t.Fatal(err)
	}
	return f
}

// lineOf is the full uuid of the fixture line whose uuid starts with prefix.
func lineOf(t *testing.T, f *File, prefix string) string {
	t.Helper()
	for _, r := range f.tree.recs {
		if strings.HasPrefix(r.uuid, prefix) {
			return r.uuid
		}
	}
	t.Fatalf("no line %s", prefix)
	return ""
}

func planPoint(t *testing.T, f *File, item string) RewindPlan {
	t.Helper()
	plan, err := f.PlanRewindPoint(item)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

// Where the conversation is cut for each kind of point, on lines Claude Code wrote.
func TestRewindPointsOnRecordedTranscripts(t *testing.T) {
	for _, tc := range []struct {
		name, file, target string
		cut, anchor        string
		moved, midTurn     bool
		turns              int
	}{
		{"an owner's message", "refusal.jsonl", "f034441f", "f034441f", "f11ea41c", false, false, 3},
		{"the text of a message that also calls a tool", "refusal.jsonl", "946edfeb", "946edfeb", "f034441f", false, true, 2},
		{"a tool call after text of the same message", "refusal.jsonl", "2650ca6b", "946edfeb", "f034441f", true, true, 2},
		{"a tool's result", "refusal.jsonl", "6062411d", "946edfeb", "f034441f", true, true, 2},
		{"the reply after a tool step", "refusal.jsonl", "264919d6", "264919d6", "6062411d", false, true, 2},
		{"the refused message", "refusal.jsonl", "f40aec32", "f40aec32", "264919d6", false, false, 2},
		{"the refusal itself goes back before the refused message", "refusal.jsonl", "36db6527", "f40aec32", "264919d6", true, false, 2},
		{"the refusal's own record", "refusal.jsonl", "b6040915", "f40aec32", "264919d6", true, false, 2},
		{"a refusal with words, under the model's name", "refusal-text.jsonl", "8c6dc3ab", "43002598", "87c3e0f4", true, false, 1},
		{"the second one, after the retry note", "refusal-text.jsonl", "6a139ffa", "43002598", "87c3e0f4", true, false, 1},
		{"the line that says the turn failed after them", "refusal-text.jsonl", "bce11290", "43002598", "87c3e0f4", true, false, 1},
		{"a message after a refused turn does not leave the refused one", "refusal.jsonl", "9ebffdf9", "f40aec32", "264919d6", true, false, 2},
		{"the second of two parallel calls", "parallel-tools.jsonl", "e87cea83", "90b77456", "824d2d36", true, true, 1},
		{"the first result of two parallel calls", "parallel-tools.jsonl", "f1321cf4", "90b77456", "824d2d36", true, true, 1},
		{"the text after thinking", "parallel-tools.jsonl", "d8d5dc22", "90b77456", "824d2d36", false, true, 1},
		{"the reply after two parallel results", "parallel-tools.jsonl", "4b1535ac", "4b1535ac", "cb139463", false, true, 1},
		{"the first message after a compaction", "compact.jsonl", "26cb77e4", "26cb77e4", "ae00c991", false, false, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := openRewindFixture(t, tc.file)
			plan := planPoint(t, f, lineOf(t, f, tc.target)+"#0")
			if !plan.Found() || plan.BeforeCompact() || plan.FirstMessage() {
				t.Fatalf("plan %+v", plan)
			}
			if plan.TargetUUID() != lineOf(t, f, tc.cut) || plan.AnchorUUID() != lineOf(t, f, tc.anchor) {
				t.Fatalf("cut %.8s at %.8s, want %s at %s", plan.TargetUUID(), plan.AnchorUUID(), tc.cut, tc.anchor)
			}
			if plan.Moved() != tc.moved || plan.MidTurn() != tc.midTurn || plan.Turns() != tc.turns {
				t.Fatalf("moved %v midTurn %v turns %d, want %v %v %d", plan.Moved(), plan.MidTurn(), plan.Turns(), tc.moved, tc.midTurn, tc.turns)
			}
		})
	}
}

func TestRewindPointFirstMessageAndBeforeCompaction(t *testing.T) {
	f, _ := openRewindFixture(t, "refusal.jsonl")
	if plan := planPoint(t, f, lineOf(t, f, "bb98caff")+"#0"); !plan.Found() || !plan.FirstMessage() || plan.AnchorUUID() != "" || plan.Turns() != 4 {
		t.Fatalf("first message: %+v", plan)
	}
	f, _ = openRewindFixture(t, "compact.jsonl")
	for _, line := range []string{"f06d7f7e", "a448fb7f", "0a3a1f20"} {
		if plan := planPoint(t, f, lineOf(t, f, line)+"#0"); !plan.Found() || !plan.BeforeCompact() || plan.AnchorUUID() != "" {
			t.Fatalf("%s before the compaction: %+v", line, plan)
		}
	}
	if plan := planPoint(t, f, "not-here#0"); plan.Found() {
		t.Fatalf("an unknown item: %+v", plan)
	}
}

// turnsBySource is a conversation whose turns were started by the owner, a supervision message, another conversation and a
// schedule, in the words Persona sends them.
func turnsBySource(round bool) *tline {
	supervise := prompts.RenderSupervise(prompts.Supervise{Level: "info", Leader: true, Background: round, Fresh: round,
		Entries: []prompts.SuperviseEntry{{ID: "t1", Title: "Check 1", Kind: "idle"}}})
	relay := prompts.RenderRelay(prompts.Relay{FromID: "conv-2", FromTitle: "Other", Tool: "conversation_send", Hop: 1, MaxHops: 3, Text: "please look at this"})
	l := &tline{}
	for i, text := range []string{"an owner's question", supervise, relay, prompts.RenderTaskRun(prompts.TaskRun{Label: "Daily check", Prompt: "look at the news"}), "a later question"} {
		n := 10 * i
		u, parent := []string{"owner", "sup", "relay", "sched", "later"}[i], ""
		if i > 0 {
			parent = []string{"owner", "sup", "relay", "sched"}[i-1] + "T"
		}
		l.user(u, parent, text, n+1)
		l.attachment(u+"P", u, "prompt_snapshot", n+2)
		l.reply(u+"A", u+"P", "answer to "+u, n+3)
		l.turnEnd(u+"T", u+"A", n+4)
	}
	return l
}

func TestRewindPointForTurnsNobodyTyped(t *testing.T) {
	for i, target := range []string{"sup", "relay", "sched"} {
		f := NewFile(writeLines(t, turnsBySource(false)))
		if _, _, err := f.RefreshSpan(); err != nil {
			t.Fatal(err)
		}
		before := allItems(f)
		plan := planPoint(t, f, target+"#0")
		anchor := []string{"ownerA", "supA", "relayA"}[i]
		if !plan.Found() || plan.AnchorUUID() != anchor || plan.Turns() != 4-i || plan.Moved() || plan.MidTurn() {
			t.Fatalf("%s: %+v", target, plan)
		}
		if plan.Authored() || plan.Prompt() != "" {
			t.Fatalf("%s: the words of a message the owner did not write are handed back: %q", target, plan.Prompt())
		}
		supervision, relayed := plan.supervision, plan.relayed
		if want := [][2]int{{1, 1}, {0, 1}, {0, 0}}[i]; [2]int{supervision, relayed} != want {
			t.Fatalf("%s: %d supervision, %d relayed, want %v", target, supervision, relayed, want)
		}
		from, last, _ := plan.Cut()
		if _, ok := f.RewoundFrom(from, last); !ok {
			t.Fatalf("%s: not cut", target)
		}
		for _, it := range allItems(f) {
			if it.Seq >= before[0].Seq+4*(i+1) {
				t.Fatalf("%s: item %s is still there", target, it.ID)
			}
		}
		// Editing stays the owner's own.
		if edit := NewFile(writeLines(t, turnsBySource(false))); true {
			_, _, _ = edit.RefreshSpan()
			if p := edit.PlanRewind(target+"#0", "", 0, nil); !p.NonUser() {
				t.Fatalf("%s can be edited: %+v", target, p)
			}
		}
	}
	f := NewFile(writeLines(t, turnsBySource(false)))
	_, _, _ = f.RefreshSpan()
	if plan := planPoint(t, f, "later#0"); !plan.Authored() || plan.Prompt() != "a later question" {
		t.Fatalf("the owner's message: %+v", plan)
	}
	// An older client names a message by its words, and counts the relayed one among those after it, as it always did.
	after := 2
	if plan := f.PlanRewind("", "an owner's question", 1, &after); !plan.Found() || plan.TargetUUID() != "owner" {
		t.Fatalf("counting by words moved: %+v", plan)
	}
}

// Rounds of the background supervisor hang beside each other: the later ones go too, though none grew from the target.
func TestRewindToASupervisionRoundTakesTheLaterRounds(t *testing.T) {
	l := &tline{}
	l.user("u0", "", "start", 1)
	l.reply("a0", "u0", "ok", 2)
	l.turnEnd("t0", "a0", 3)
	for i := 1; i <= 4; i++ {
		r := fmt.Sprintf("r%d", i)
		l.user(r, "a0", roundText(i, true), 10*i)
		l.reply(r+"a", r, "done", 10*i+1)
		l.turnEnd(r+"t", r+"a", 10*i+2)
	}
	p := writeLines(t, l)
	f := openRewound(t, p)
	plan := planPoint(t, f, "r2#0")
	if plan.AnchorUUID() != "a0" || plan.Turns() != 3 {
		t.Fatalf("%+v", plan)
	}
	from, last, keep := plan.Cut()
	if !keep {
		t.Fatal("the file alone does not show that rounds were cut")
	}
	if _, ok := f.RewoundFrom(from, last); !ok {
		t.Fatal("not cut")
	}
	words := strings.Join(roundWords(allItems(f)), "|")
	if strings.Count(words, "📋") != 1 {
		t.Fatalf("left: %q", words)
	}
	if pts := f.BranchPoints(); len(pts) != 1 || pts[0].RootUUID != "r2" {
		t.Fatalf("one cut is one branch: %+v", pts)
	}
	if items, _, err := f.BranchSubtree("r2", false); err != nil || len(roundWords(items)) != 6 {
		t.Fatalf("the branch holds %q (%v)", roundWords(items), err)
	}
}

// A cut stays out of the conversation for a reader that opens the file again, before and after the next message, with the
// same history token; the next message is not taken for part of it.
func TestRewindCutSurvivesReopeningAndTheNextMessage(t *testing.T) {
	for _, tc := range []struct{ name, file, target, parent string }{
		{"in the middle of a turn", "refusal.jsonl", "264919d6", "6062411d"},
		{"before the first reply of a turn", "parallel-tools.jsonl", "d8d5dc22", "824d2d36"},
		{"before a refused turn", "refusal.jsonl", "36db6527", "264919d6"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, path := openRewindFixture(t, tc.file)
			plan := planPoint(t, f, lineOf(t, f, tc.target)+"#0")
			from, last, _ := plan.Cut()
			parent := lineOf(t, f, tc.parent)
			span, ok := f.RewoundFrom(from, last)
			if !ok {
				t.Fatal("not cut")
			}
			left := ids(allItems(f))
			again := openRewound(t, path)
			if !again.RestoreCuts([]assistantwire.RewindCut{{From: from, Last: last}}) || ids(allItems(again)) != left || again.End().History != span.History {
				t.Fatalf("opened again: %s (%s), want %s (%s)", ids(allItems(again)), again.End().History, left, span.History)
			}
			more := &tline{}
			more.user("next", parent, "go on from here", 100)
			more.reply("nextA", "next", "going on", 101)
			appendLines(t, path, more)
			for name, g := range map[string]*File{"following": f, "opened again": openRewound(t, path)} {
				if name == "following" {
					if _, _, err := g.RefreshSpan(); err != nil {
						t.Fatal(err)
					}
				} else {
					g.RestoreCuts([]assistantwire.RewindCut{{From: from, Last: last}})
				}
				if got := ids(allItems(g)); got != left+" next#0 nextA#0" || g.End().History != span.History {
					t.Fatalf("%s after the next message: %s (%s), want %s (%s)", name, got, g.End().History, left+" next#0 nextA#0", span.History)
				}
			}
		})
	}
}

func TestRestoreCutsLeavesALineClaudeWentOnFrom(t *testing.T) {
	f, path := openRewindFixture(t, "refusal.jsonl")
	from, last := lineOf(t, f, "264919d6"), lineOf(t, f, "f3d5eaf0")
	more := &tline{}
	more.user("next", last, "it went on after all", 100)
	appendLines(t, path, more)
	g := openRewound(t, path)
	all := ids(allItems(g))
	if g.RestoreCuts([]assistantwire.RewindCut{{From: from, Last: last}}) || ids(allItems(g)) != all {
		t.Fatalf("left out: %s of %s", ids(allItems(g)), all)
	}
}

// A file cut short since (a refused turn pruned) no longer has the last line: what comes after stays.
func TestRestoreCutsWithoutTheLastLineKeepsLaterTurns(t *testing.T) {
	l := &tline{}
	l.user("u1", "", "one", 1)
	l.reply("a1", "u1", "first", 2)
	l.user("u2", "a1", "two", 3)
	l.reply("a2", "u2", "second", 4)
	l.user("u3", "a1", "three", 5)
	l.reply("a3", "u3", "third", 6)
	f := openRewound(t, writeLines(t, l))
	f.RestoreCuts([]assistantwire.RewindCut{{From: "u2", Last: "gone"}})
	want(t, allItems(f), "one", "first", "three", "third")
}

// The same for a conversation opened at its end, where the cut's first line is only read later: by scrolling back, or by the scan
// that lists what the owner wrote. Everything after the cut stays.
func TestACutWithoutItsLastLineBeforeTheOpenedPart(t *testing.T) {
	defer func(w int64) { windowBytes = w }(windowBytes)
	windowBytes = 4096
	l := &tline{}
	l.user("u1", "", "one", 1)
	l.reply("a1", "u1", "first", 2)
	l.user("u2", "a1", "two", 3)
	l.reply("a2", "u2", "second", 4)
	parent, whole := "a1", []string{"u1#0", "a1#0"}
	for i := range 40 {
		u, a := fmt.Sprintf("n%d", i), fmt.Sprintf("n%dA", i)
		l.user(u, parent, strings.Repeat("x", 500), 10+i*2)
		l.reply(a, u, strings.Repeat("y", 500), 11+i*2)
		parent, whole = a, append(whole, u+"#0", a+"#0")
	}
	path := writeLines(t, l)
	for name, readOn := range map[string]func(*File){
		"scrolling back": func(*File) {},
		"the scan": func(f *File) {
			if _, err := f.CompactUserInputs(t.Context(), 0); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := openRewound(t, path)
			if f.base < 4 {
				t.Fatalf("the cut is in the part opened: %d", f.base)
			}
			shown := ids(f.items)
			f.RestoreCuts([]assistantwire.RewindCut{{From: "u2", Last: "gone", Keep: true}})
			readOn(f)
			if got := ids(f.items); got != shown {
				t.Fatalf("shows %s, want %s", got, shown)
			}
			for f.loadOlder() > 0 {
			}
			if got := ids(allItems(f)); got != strings.Join(whole, " ") {
				t.Fatalf("read back to the start: %s", got)
			}
		})
	}
}

// Rewinding twice before the next message: the second cut starts earlier and takes the first one's lines with it. A reader of the
// file alone would find neither, since the supervision round hangs beside the owner's turn, so it has to be remembered.
func TestSecondRewindBeforeTheNextMessageIsRemembered(t *testing.T) {
	l := &tline{}
	l.user("u0", "", "start", 1)
	l.reply("a0", "u0", "ok", 2)
	l.user("u1", "a0", "owner question", 10)
	l.reply("a1", "u1", "ok1", 11)
	l.user("r1", "a0", roundText(1, true), 20)
	l.reply("r1a", "r1", "done", 21)
	path := writeLines(t, l)
	f := openRewound(t, path)
	from, last, keep := planPoint(t, f, "r1#0").Cut()
	if _, ok := f.RewoundFrom(from, last); !ok || !keep {
		t.Fatalf("the round: cut %v, keep %v", ok, keep)
	}
	from, last, keep = planPoint(t, f, "u1#0").Cut()
	if _, ok := f.RewoundFrom(from, last); !ok || !keep {
		t.Fatalf("the turn before it: cut %v, keep %v", ok, keep)
	}
	more := &tline{}
	more.user("u2", "a0", "instead", 30)
	more.reply("a2", "u2", "ok2", 31)
	appendLines(t, path, more)
	again := openRewound(t, path)
	again.RestoreRewinds([]assistantwire.RewindCut{{From: from, Last: last, Keep: keep}}, nil, "")
	if got := ids(allItems(again)); got != "u0#0 a0#0 u2#0 a2#0" {
		t.Fatalf("opened again: %s", got)
	}
}

// A resume copies lines. A copy of a cut's first line further on opens no second cut, whose end is long past.
func TestRepeatedFirstLineOfACutHidesNothingLater(t *testing.T) {
	l := &tline{}
	l.user("u1", "", "one", 1)
	l.reply("a1", "u1", "first", 2)
	l.user("u2", "a1", "two", 3)
	l.reply("a2", "u2", "second", 4)
	l.user("u3", "a2", "three", 5)
	l.reply("a3", "u3", "third", 6)
	l.user("v3", "u2", "three again", 7)
	l.reply("b3", "v3", "third again", 8)
	l.reply("a2", "u2", "second", 9)
	l.user("u4", "b3", "four", 10)
	l.reply("a4", "u4", "fourth", 11)
	f := NewFile(writeLines(t, l))
	f.RestoreCuts([]assistantwire.RewindCut{{From: "a2", Last: "a3", Keep: true}})
	if _, _, err := f.RefreshSpan(); err != nil {
		t.Fatal(err)
	}
	if got := ids(allItems(f)); got != "u1#0 a1#0 u2#0 v3#0 b3#0 u4#0 a4#0" {
		t.Fatalf("shows %s", got)
	}
}

// A copy of an early line at the end of the file is not where the cut ends.
func TestRepeatedLastLineStillCutsToTheEnd(t *testing.T) {
	l := &tline{}
	l.user("u0", "", "start", 1)
	l.reply("a0", "u0", "ok", 2)
	l.user("r1", "a0", roundText(1, true), 10)
	l.reply("r1a", "r1", "done 1", 11)
	l.user("r2", "a0", roundText(2, true), 20)
	l.reply("r2a", "r2", "done 2", 21)
	l.user("u0", "", "start", 22)
	path := writeLines(t, l)
	f := openRewound(t, path)
	from, last, keep := planPoint(t, f, "r1#0").Cut()
	f.RewoundFrom(from, last)
	again := openRewound(t, path)
	again.RestoreCuts([]assistantwire.RewindCut{{From: from, Last: last, Keep: keep}})
	for name, g := range map[string]*File{"cut": f, "opened again": again} {
		if got := ids(allItems(g)); last != "r2a" || got != "u0#0 a0#0 u0#0" { // the copy itself is shown, cut or not
			t.Fatalf("%s: to %s, shows %s", name, last, got)
		}
	}
}

// What a plan says has come since an earlier one: the token of the transcript does not change when lines are only added.
func TestPlanSaysWhatArrivedSinceABoundary(t *testing.T) {
	l := &tline{}
	l.user("u1", "", "one", 1)
	l.reply("a1", "u1", "first", 2)
	l.user("u2", "a1", "two", 3)
	path := writeLines(t, l)
	f := openRewound(t, path)
	history, boundary := f.End().History, planPoint(t, f, "u2#0").Preview().Boundary
	since := func(add func(*tline)) ([]string, bool, bool) {
		more := &tline{}
		add(more)
		appendLines(t, path, more)
		if _, _, err := f.RefreshSpan(); err != nil {
			t.Fatal(err)
		}
		return planPoint(t, f, "u2#0").Since(boundary)
	}
	if arrived, spoken, ok := since(func(m *tline) { m.turnEnd("e1", "u2", 4) }); len(arrived) != 0 || spoken || !ok {
		t.Fatalf("a record beside the conversation: %v %v %v", arrived, spoken, ok)
	}
	if arrived, spoken, ok := since(func(m *tline) { m.reply("a2", "u2", "second", 5) }); len(arrived) != 0 || !spoken || !ok {
		t.Fatalf("the turn goes on: %v %v %v", arrived, spoken, ok)
	}
	midway := `{"type":"attachment","uuid":"q1","parentUuid":"a2","timestamp":"2026-12-24T08:00:06Z","attachment":{"type":"queued_command","source_uuid":"sent-1","commandMode":"prompt","prompt":"taken in midway"}}`
	if arrived, _, ok := since(func(m *tline) { m.add(midway); m.user("u3", "a2", "three", 7) }); !slices.Equal(arrived, []string{"sent-1", "u3"}) || !ok {
		t.Fatalf("two messages came: %v %v", arrived, ok)
	}
	plan := planPoint(t, f, "u2#0")
	if f.End().History != history || !plan.Removes("sent-1") || !plan.Removes("u3") || plan.Removes("u1") {
		t.Fatalf("history %s, was %s; removes %v %v %v", f.End().History, history, plan.Removes("sent-1"), plan.Removes("u3"), plan.Removes("u1"))
	}
	if _, _, ok := plan.Since("gone"); ok {
		t.Fatal("a line the file does not have")
	}
}

func ids(items []proto.Item) string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.ID
	}
	return strings.Join(out, " ")
}

// What a rewind left out is told by what was shown before and after it: the items in order, and what it goes on after. Of very many
// the middle is told by its ids alone, and no picture travels with it.
func TestCutOfIsWhatWent(t *testing.T) {
	list := func(names ...string) (out []proto.Item) {
		for _, name := range names {
			out = append(out, proto.Item{ID: name, Image: &proto.Image{Data: "AAAA"}})
		}
		return out
	}
	var many []string
	for i := range MaxBranchItems + 3 {
		many = append(many, strconv.Itoa(i))
	}
	for _, tc := range []struct {
		before, now, want []string
		after             string
		omitted           []string
	}{
		{before: []string{"a", "b", "c", "d"}, now: []string{"a", "b"}, want: []string{"c", "d"}, after: "b"},
		{before: []string{"a", "b"}, want: []string{"a", "b"}},
		{before: []string{"a", "b"}, now: []string{"a", "b", "c"}},
		{before: append([]string{"a"}, many...), now: []string{"a"}, after: "a", want: slices.Concat(many[:1000], many[1003:]), omitted: many[1000:1003]},
	} {
		raw, _ := json.Marshal(CutOf(list(tc.before...), list(tc.now...)).Report(true, func(items []proto.Item) { items[0].Withdrawn = true }, map[string]any{}))
		var got struct {
			Cut assistantwire.RewindReport `json:"cut"`
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		var omitted []string
		for _, id := range got.Cut.Omitted {
			omitted = append(omitted, string(id))
		}
		if ids(got.Cut.Items) != strings.Join(tc.want, " ") || string(got.Cut.After) != tc.after || !slices.Equal(omitted, tc.omitted) {
			t.Errorf("%d to %d items: %d after %q, without %v", len(tc.before), len(tc.now), len(got.Cut.Items), got.Cut.After, omitted)
		}
		if slices.ContainsFunc(got.Cut.Items, func(it proto.Item) bool { return it.Image == nil || it.Image.Data != "" }) {
			t.Error("a picture's data was told")
		}
		if len(got.Cut.Items) > 0 && !got.Cut.Items[0].Withdrawn {
			t.Error("the items were not finished")
		}
		if got := CutOf(list(tc.before...), list(tc.now...)).Report(false, nil, map[string]any{}); len(got) != 0 {
			t.Errorf("told unasked: %v", got)
		}
	}
}

// An answer that is too large does not arrive, so of very much text the middle is told by its ids alone too.
func TestCutOfFitsAnAnswer(t *testing.T) {
	items := []proto.Item{{ID: "kept"}}
	for i := range 1500 {
		items = append(items, proto.Item{ID: strconv.Itoa(i), Text: strings.Repeat("a", 47<<10)})
	}
	raw, err := json.Marshal(CutOf(items, items[:1]).Report(true, nil, map[string]any{}))
	var got struct {
		Cut assistantwire.RewindReport `json:"cut"`
	}
	if err != nil || json.Unmarshal(raw, &got) != nil || len(raw) > maxReport+1<<20 || len(raw) < maxReport/2 {
		t.Fatalf("%d bytes, %v", len(raw), err)
	}
	n := len(got.Cut.Items)
	if n+len(got.Cut.Omitted) != 1500 || got.Cut.Items[0].ID != "0" || got.Cut.Items[n-1].ID != "1499" || string(got.Cut.Omitted[0]) != strconv.Itoa((n+1)/2) {
		t.Fatalf("%d items from %s to %s, %d omitted from %s", n, got.Cut.Items[0].ID, got.Cut.Items[n-1].ID, len(got.Cut.Omitted), got.Cut.Omitted[0])
	}
}

// A rewind to the first message has a new transcript started in place of the old one. The old one is listed as a branch of the new
// one, before its first message and after, and can be read.
func TestATranscriptStartedAnewListsTheOldOne(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chat.jsonl")
	write := func(lines ...string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	said := func(role, uuid, parent string) string {
		return `{"type":"` + role + `","uuid":"` + uuid + `","parentUuid":` + parent + `,"timestamp":"2026-01-02T10:00:00Z","message":{"id":"m` + uuid + `","role":"` + role + `","content":[{"type":"text","text":"words of ` + uuid + `"}]}}`
	}
	// The first line is a record that shows, and no message: the rewind to the first message does not take it.
	write(`{"type":"system","subtype":"api_error","uuid":"s0","parentUuid":null,"timestamp":"2026-01-02T10:00:00Z","durationMs":5}`,
		said("user", "u1", "null"), said("assistant", "a1", `"u1"`), said("user", "u2", `"a1"`), said("assistant", "a2", `"u2"`))
	if err := os.Rename(path, ResetPath(path)); err != nil {
		t.Fatal(err)
	}
	write(said("user", "n1", "null"), said("assistant", "b1", `"n1"`))
	f := NewFile(path)
	if _, _, err := f.RefreshSpan(); err != nil {
		t.Fatal(err)
	}
	shown, _, span := f.Page(0, 100)
	if ids(shown) != "n1#0 b1#0" || !strings.HasSuffix(span.History, ".r1") {
		t.Fatalf("shows %s, history %s", ids(shown), span.History)
	}
	got := f.Branches()
	if len(got) != 1 || got[0].RootUUID != "u1" || got[0].AnchorUUID != "" || got[0].SupersededUUID != "n1" || !got[0].Manual || got[0].ItemCount != 4 {
		t.Fatalf("branches %+v", got)
	}
	if items, _, err := f.Branch("u1", false); err != nil || ids(items) != "u1#0 a1#0 u2#0 a2#0" {
		t.Fatalf("the branch has %s, %v", ids(items), err)
	}
	if _, _, err := f.Branch("u2", false); err == nil {
		t.Fatal("a line inside it is a branch of its own")
	}
}

// A message that was sent is in the transcript as the line that started a turn, or as one taken into a running turn. Its id in
// somebody's words does not count.
func TestWasSent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chat.jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"user","uuid":"id-1","message":{"role":"user","content":"about id-3"}}
{"type":"attachment","uuid":"x","attachment":{"type":"queued_command","source_uuid":"id-2"}}
{"type":"assistant","uuid":"id-4","parentUuid":"id-1"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]bool{"id-1": true, "id-2": true, "id-3": false, "id-4": false, "": false} {
		if got := WasSent(path, id); got != want {
			t.Errorf("%q: %v", id, got)
		}
	}
	if WasSent(path+".gone", "id-1") {
		t.Error("in a file that is not there")
	}
}
