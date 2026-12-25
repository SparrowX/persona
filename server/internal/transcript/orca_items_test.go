package transcript

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// orcaLog writes a chat as its agent's transcript would have it, a line a second: Claude Code's, or a Codex rollout. by
// is who ran it: the entrypoint on every line, or the originator on the first.
type orcaLog struct {
	b     strings.Builder
	codex bool
	by    string
	n     int
}

func newOrcaLog(codex bool, by string) *orcaLog {
	l := &orcaLog{codex: codex, by: by}
	if codex {
		l.line(map[string]any{"type": "session_meta", "payload": map[string]any{"id": "thread", "cwd": "/home/example/notes", "originator": by, "thread_source": "user"}})
	}
	return l
}

func orcaAt(n int) time.Time { return time.Date(2026, 1, 2, 3, 0, n, 0, time.UTC) }

func (l *orcaLog) line(m map[string]any) {
	l.n++
	m["timestamp"] = orcaAt(l.n).Format(time.RFC3339)
	if !l.codex {
		m["uuid"] = fmt.Sprintf("l%d", l.n)
		if l.by != "" {
			m["entrypoint"] = l.by
		}
	}
	b, _ := json.Marshal(m)
	l.b.Write(append(b, '\n'))
}

func (l *orcaLog) event(payload map[string]any) {
	l.line(map[string]any{"type": "event_msg", "payload": payload})
}

func (l *orcaLog) item(kind, phase, text string) {
	l.event(map[string]any{"type": "item_completed", "item": map[string]any{"type": kind, "id": fmt.Sprintf("i%d", l.n), "phase": phase,
		"content": []map[string]any{{"type": "text", "text": text}}}})
}

// ask is a message that starts a turn.
func (l *orcaLog) ask(text string) {
	if l.codex {
		l.event(map[string]any{"type": "task_started", "turn_id": fmt.Sprintf("t%d", l.n)})
		l.item("UserMessage", "", text)
		return
	}
	l.line(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": textBlocks(text)}})
}

// steer is a message taken in while the turn runs.
func (l *orcaLog) steer(text string) {
	if l.codex {
		l.item("UserMessage", "", text)
		return
	}
	l.line(map[string]any{"type": "attachment", "attachment": map[string]any{"type": "queued_command", "commandMode": "prompt", "prompt": textBlocks(text)}})
}

// say is a text of the agent's: on its way (then a tool call follows), or the end of its turn.
func (l *orcaLog) say(text string, end bool) {
	phase, stop := "commentary", "tool_use"
	if end {
		phase, stop = "final_answer", "end_turn"
	}
	if l.codex {
		l.item("AgentMessage", phase, text)
		if end {
			l.event(map[string]any{"type": "task_complete"})
		}
		return
	}
	l.line(map[string]any{"type": "assistant", "message": map[string]any{"id": fmt.Sprintf("m%d", l.n), "role": "assistant", "model": "claude-test",
		"stop_reason": stop, "content": textBlocks(text)}})
}

func (l *orcaLog) tool() {
	id := fmt.Sprintf("call%d", l.n)
	if l.codex {
		l.event(map[string]any{"type": "item_completed", "item": map[string]any{"type": "CommandExecution", "id": id, "command": []string{"ls"}, "status": "completed", "aggregated_output": "notes.md"}})
		return
	}
	l.line(map[string]any{"type": "assistant", "message": map[string]any{"id": fmt.Sprintf("m%d", l.n), "role": "assistant", "model": "claude-test", "stop_reason": "tool_use",
		"content": []map[string]any{{"type": "tool_use", "id": id, "name": "Bash", "input": map[string]any{"command": "ls"}}}}})
	l.line(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []map[string]any{{"type": "tool_result", "tool_use_id": id, "content": "notes.md"}}}})
}

// read parses the lines from the one numbered from on into a Meta that starts there.
func (l *orcaLog) read(from int, m *Meta) (items []proto.Item) {
	for i, line := range strings.Split(strings.TrimSpace(l.b.String()), "\n") {
		if i+1 >= from {
			items = append(items, ParseLine(i+1, []byte(line), m)...)
		}
	}
	return items
}

func (l *orcaLog) file(t *testing.T) *File {
	t.Helper()
	p := filepath.Join(t.TempDir(), "chat.jsonl")
	if err := os.WriteFile(p, []byte(l.b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	f := NewFile(p)
	if _, err := f.Refresh(); err != nil {
		t.Fatal(err)
	}
	return f
}

// orcaRuns are the two transcripts a chat of Orca's can be, and the same ones of anything else.
var orcaRuns = map[string]struct {
	codex  bool
	by     string
	others []string
}{
	"claude": {false, "orca", []string{"cli", "sdk-cli", "claude-desktop", "orca-terminal", ""}},
	"codex":  {true, "orca_desktop", []string{"codex-tui", "Codex Desktop", ""}},
}

// saidBy is who an item is from, in a word: the owner (""), the sender's name, or the kind of automated input.
func saidBy(it proto.Item) string {
	if it.Source != nil {
		return it.Source.Kind + ":" + it.Source.Title
	}
	return it.From
}

// One line of an Orca chat as the items people see: whose it is, the words, one item for each mail. The same text in a
// session Orca does not run is as typed, whoever runs that one.
func TestOrcaChatLines(t *testing.T) {
	const words, run, notice = "Yes, delete them.\n\n- but keep `main`", "scheduled_task:", "notice:Orca"
	mail := func(subject, body string) string {
		return orcaMailOf(orcaPeerAddr, "status", subject, body, orcaReply)
	}
	kept := orcaRules + "\n\n" + orcaWork + "\n\n" + words
	notified := "It said:\n<task-notification>\n<task-id>b1</task-id>\n<status>completed</status>\n</task-notification>\nDelete them."
	type said struct{ by, text string }
	for name, c := range map[string]struct {
		text string
		want []said
	}{
		"as typed":         {words, []said{{"", words}}},
		"context in front": {strings.Join([]string{orcaMemory, orcaChats, orcaWork, words}, "\n\n"), []said{{"", words}}},
		"nothing but context": {
			orcaChats, nil},
		"a run":              {orcaRunSay + "\n\n" + orcaChats + "\n\nWrite the morning brief.", []said{{run, "Write the morning brief."}}},
		"a mail":             {mail("The notes", "They are ready.") + "\n\n" + orcaMailNote, []said{{FromSession, "The notes\n\nThey are ready."}}},
		"two mails":          {orcaChats + "\n\n" + mail("One", "First.") + "\n\n" + mail("Two", "Second."), []said{{FromSession, "One\n\nFirst."}, {FromSession, "Two\n\nSecond."}}},
		"a mail on a task":   {mail("Done", notified), []said{{FromSession, "Done\n\n" + notified}}},
		"a mail cut short":   {strings.TrimSuffix(mail("The notes", "Delete them."), orcaMailRule), []said{{FromSession, strings.TrimSpace(strings.TrimSuffix(mail("The notes", "Delete them."), orcaMailRule))}}},
		"an update of items": {orcaMailOf("ORCA:ITEMS (orca:items)", "status", "Your owner updated item 14", "- moved it to In progress"), []said{{notice, "Your owner updated item 14\n\n- moved it to In progress"}}},
		"the owner in a chat app": {orcaChatOf("Slack · direct message", "<@U01> (your owner)", "[Orca: their message]", orcaData("Is it done?")),
			[]said{{"", "Is it done?"}}},
		"a colleague in one": {orcaChatOf("Slack · direct message", "<@U02|Alice Example>, who has access (not your owner)", "[Orca: their message]", orcaData("Is it done?")),
			[]said{{"Alice Example", "Is it done?"}}},
		"a worker's brief":       {orcaWorkerBrief, []said{{FromSession, orcaWorkerBrief}}},
		"the owner in a room":    {orcaRoomOf("Green.", "Original human instruction", words), []said{{"", words}}},
		"the owner on a page":    {orcaChats + "\n\nWhat is this?\n\n" + orcaVisualLine, []said{{"", "What is this?\n\n" + orcaVisualLine}}}, // looked for in replies only
		"rules with no end mark": {kept, []said{{"", orcaKept(orcaRules) + words}}},
		"rules alone":            {orcaRules + "\n\n" + words, []said{{notice, orcaRules + "\n\n" + words}}},
	} {
		for run, r := range orcaRuns {
			for _, steered := range []bool{false, true} {
				l := newOrcaLog(r.codex, r.by)
				if steered {
					l.ask("Start.")
				}
				(map[bool]func(string){false: l.ask, true: l.steer})[steered](c.text)
				items := l.read(1, &Meta{})
				if steered {
					items = items[1:]
				}
				var got []said
				for i, it := range items {
					got = append(got, said{saidBy(it), it.Text})
					if it.Role != "user" || it.Kind != proto.KindText || it.Queued != steered || it.Wake {
						t.Errorf("%s, %s, steered %v: %+v", name, run, steered, it)
					}
					if part := it.ID[strings.LastIndexByte(it.ID, '#')+1:]; (part == "0") != (i == 0) {
						t.Errorf("%s, %s: item %d is numbered %s", name, run, i, it.ID)
					}
				}
				if !reflect.DeepEqual(got, c.want) {
					t.Errorf("%s, %s, steered %v: %q, want %q", name, run, steered, got, c.want)
				}
			}
			for _, by := range r.others {
				l := newOrcaLog(r.codex, by)
				l.ask(c.text)
				if it := only(t, l.read(1, &Meta{})); saidBy(it) != "" || it.Text != strings.TrimSpace(c.text) {
					t.Errorf("%s, %s run by %q: %q from %q", name, run, by, it.Text, saidBy(it))
				}
			}
		}
	}
	if got := Title(orcaKept(orcaRules) + words); got != words {
		t.Errorf("the title of a message behind rules: %q", got)
	}
}

// What a subagent is told and answers is between two agents, also in a chat Orca runs.
func TestOrcaChatSubagentsAsWritten(t *testing.T) {
	l := newOrcaLog(false, "orca")
	l.ask(orcaRunSay + "\n\nCount the notes.")
	l.say("NO_REPLY", true)
	items := l.read(1, &Meta{Sidechain: true})
	if len(items) != 2 || items[0].Source != nil || !strings.HasPrefix(items[0].Text, orcaRunSay) || items[1].Text != "NO_REPLY" || items[1].CodexHeartbeatQuiet {
		t.Fatalf("a subagent's own transcript: %+v", items)
	}
	sub := &orcaLog{codex: true}
	sub.line(map[string]any{"type": "session_meta", "payload": map[string]any{"id": "thread", "originator": "orca_desktop", "thread_source": "subagent"}})
	sub.ask(orcaRunSay + "\n\nCount the notes.")
	sub.say("NO_REPLY", true)
	items = sub.read(1, &Meta{})
	if len(items) != 2 || items[0].Source != nil || items[1].Text != "NO_REPLY" || items[1].CodexHeartbeatQuiet {
		t.Fatalf("a Codex subagent's rollout: %+v", items)
	}
}

// NO_REPLY alone is a quiet end: an item that says so, and never the agent's last words. Words beside the marker are an
// answer without it.
func TestOrcaQuietEnd(t *testing.T) {
	for run, r := range orcaRuns {
		chat := func(by string) *orcaLog {
			l := newOrcaLog(r.codex, by)
			l.ask("Merge the notes.")
			l.say("All merged.", true)
			return l
		}
		l := chat(r.by)
		l.ask(orcaRunSay + "\n\nLook at the queue.")
		l.say("NO_REPLY", true)
		var m Meta
		items := l.read(1, &m)
		quiet := items[len(items)-1]
		if quiet.Role != "assistant" || quiet.Kind != proto.KindText || !quiet.CodexHeartbeatQuiet || quiet.Text != OrcaQuietText || quiet.Narration {
			t.Fatalf("%s: the quiet reply %+v", run, quiet)
		}
		if !m.QuietEnd || m.LastText != "All merged." || m.TurnAnswer() != "All merged." {
			t.Fatalf("%s: quiet %v, last words %q, answer %q", run, m.QuietEnd, m.LastText, m.TurnAnswer())
		}
		if !m.LastPromptAt.Equal(orcaAt(map[bool]int{false: 1, true: 3}[r.codex])) {
			t.Fatalf("%s: a run is no message to answer a question with: last prompt %v", run, m.LastPromptAt)
		}

		// What it said on the way does not make the turn an answer, and going on after the marker takes it back.
		l.ask(orcaRunSay + "\n\nLook again.")
		l.say("Let me look at the queue first.", false)
		l.tool()
		l.say("**NO_REPLY**", true)
		m = Meta{}
		if l.read(1, &m); !m.QuietEnd {
			t.Fatalf("%s: a quiet turn that said something on the way is not quiet", run)
		}
		l.ask("And now?")
		m = Meta{}
		if l.read(1, &m); m.QuietEnd {
			t.Fatalf("%s: still quiet as the next turn runs", run)
		}
		l.say("One is waiting.\n\nNO_REPLY", true)
		m = Meta{}
		items = l.read(1, &m)
		last := items[len(items)-1]
		if m.QuietEnd || m.LastText != "One is waiting." || last.Text != "One is waiting." || last.CodexHeartbeatQuiet {
			t.Fatalf("%s: words beside the marker: %v %q, item %+v", run, m.QuietEnd, m.LastText, last)
		}

		// A page it shows (orca_visual.go) is an answer, alone or beside the marker.
		for _, reply := range []string{orcaVisualLine, orcaVisualLine + "\n\nNO_REPLY", "NO_REPLY\n" + orcaVisualLine} {
			l := chat(r.by)
			l.ask("Show the latency.")
			l.say(reply, true)
			var m Meta
			items := l.read(1, &m)
			page, before := items[len(items)-1], items[len(items)-2]
			if m.QuietEnd || m.LastText != "Latency by region" || page.Kind != proto.KindVisualization || before.Role != "user" {
				t.Fatalf("%s: %q is quiet %v, last words %q, items %+v", run, reply, m.QuietEnd, m.LastText, items)
			}
		}

		// In any other session it is what the agent said.
		for _, by := range r.others {
			l := chat(by)
			l.ask("Look at the queue.")
			l.say("NO_REPLY", true)
			var m Meta
			items := l.read(1, &m)
			if last := items[len(items)-1]; m.QuietEnd || m.LastText != "NO_REPLY" || last.Text != "NO_REPLY" || last.CodexHeartbeatQuiet {
				t.Fatalf("%s run by %q: %v %q, item %+v", run, by, m.QuietEnd, m.LastText, last)
			}
		}
	}
}

// A chat's title is the first thing said in it: what the owner wrote without the context, a run's instructions, a
// mail's subject; never a notice of Orca's.
func TestOrcaChatTitle(t *testing.T) {
	for name, c := range map[string]struct {
		first []string
		want  string
	}{
		"the owner":       {[]string{orcaChats + "\n\nSort the notes."}, "Sort the notes."},
		"behind rules":    {[]string{orcaSoul + "\n\n" + orcaChats + "\n\nSort the notes."}, "Sort the notes."},
		"a run":           {[]string{orcaRunSay + "\n\nWrite the morning brief."}, "Write the morning brief."},
		"a mail":          {[]string{orcaMailOf(orcaPeerAddr, "status", "The notes", "Ready.")}, "The notes\n\nReady."},
		"a worker":        {[]string{orcaWorkerBrief}, orcaWorkerBrief}, // as written: the node tells a worker by it (orcahost.DispatchOf)
		"a new bot":       {[]string{orcaFirst + "\nOrca: you were just created. Start your first-run setup.", "Watch the notes."}, "Watch the notes."},
		"context, no one": {[]string{orcaChats, "Watch the notes."}, "Watch the notes."},
	} {
		for run, r := range orcaRuns {
			l := newOrcaLog(r.codex, r.by)
			for _, text := range c.first {
				l.ask(text)
				l.say("Right.", true)
			}
			var m Meta
			l.read(1, &m)
			if m.FirstUser != c.want {
				t.Errorf("%s, %s: %q, want %q", name, run, m.FirstUser, c.want)
			}
		}
	}
}

// What waits in Claude Code's queue is shown as the chat will show it: the words, another sender's under their name, and
// nothing for a run or a notice. The entry goes when Claude Code takes it back, whatever it is shown as.
func TestOrcaChatQueue(t *testing.T) {
	mail := orcaMailOf(orcaPeerAddr, "status", "The notes", "They are ready.")
	op := func(l *orcaLog, op, content string) {
		l.line(map[string]any{"type": "queue-operation", "operation": op, "content": content})
	}
	for by, want := range map[string][]string{
		"orca": {"Sort them.", "【来自 " + FromSession + "】The notes\n\nThey are ready."},
		"cli":  {orcaRunSay + "\n\nWrite the brief.", orcaChats + "\n\nSort them.", mail},
	} {
		l := newOrcaLog(false, by)
		l.ask("Start.")
		l.by = "" // these lines name no client: the chat is the one the lines before are of
		for _, text := range []string{orcaRunSay + "\n\nWrite the brief.", orcaChats + "\n\nSort them.", mail, orcaChats + "\n\nNever mind."} {
			op(l, "enqueue", text)
		}
		op(l, "remove", orcaChats+"\n\nNever mind.")
		var m Meta
		l.read(1, &m)
		if !reflect.DeepEqual(m.Queue, want) {
			t.Errorf("run by %s: %q, want %q", by, m.Queue, want)
		}
		op(l, "dequeue", "")
		m = Meta{}
		l.read(1, &m)
		if by == "orca" && !reflect.DeepEqual(m.Queue, want) {
			t.Errorf("the run was taken first, and was not shown: %q", m.Queue)
		}
	}
}

// Pages, the input index and a full item read an Orca chat alike however little of its file is parsed: a Codex
// rollout says on its first line only who runs it, which a window at the end does not hold.
func TestOrcaChatReadByItsEnd(t *testing.T) {
	old := windowBytes
	t.Cleanup(func() { windowBytes = old })
	for run, r := range orcaRuns {
		l := newOrcaLog(r.codex, r.by)
		for i := range 40 {
			l.ask(fmt.Sprintf("%s\n\nQuestion %02d.", orcaChats, i))
			l.say(fmt.Sprintf("Answer %02d.", i), true)
			l.ask(fmt.Sprintf("%s\n\n%s\n\nRun %02d.", orcaRunSay, orcaMemory, i))
			l.tool()
			l.say("NO_REPLY", true)
		}
		windowBytes = 1 << 40
		whole := l.file(t)
		all, _, _ := whole.Page(0, 1000)
		windowBytes = 4 << 10
		f := l.file(t)
		if f.base == 0 {
			t.Fatalf("%s: the fixture is read whole", run)
		}
		index, err := f.CompactUserInputs(context.Background(), 0)
		if err != nil || index.Total != 40 {
			t.Fatalf("%s: %d inputs, %v; want the owner's 40", run, index.Total, err)
		}
		previews, err := f.InputPreviews(context.Background(), proto.InputPreviewRequest{Positions: []proto.UserInputRef{index.Inputs[0].Ref()}, BeforeSeq: index.Inputs[1].Seq})
		if err != nil || len(previews.Inputs) != 1 || previews.Inputs[0].Preview != "Question 00." || previews.Inputs[0].Answer != "Answer 00." {
			t.Fatalf("%s: the first question's preview: %+v, %v", run, previews.Inputs, err)
		}
		for before := 0; ; {
			page, more, _ := f.PageTurns(before, 3, 200)
			for _, it := range page {
				i := 0
				for i < len(all) && all[i].ID != it.ID {
					i++
				}
				if i == len(all) || !reflect.DeepEqual(all[i], it) {
					t.Fatalf("%s: an item of a page is not the one of a whole read: %+v", run, it)
				}
			}
			if !more {
				break
			}
			before = page[0].Seq
		}
		for _, it := range all {
			full, err := f.Full(it.ID)
			if err != nil || full.Text != it.Text || saidBy(full) != saidBy(it) {
				t.Fatalf("%s: %s in full: %q, %v; want %q", run, it.ID, full.Text, err, it.Text)
			}
		}
	}
}

// What a reader starting inside a file goes by, and a prompt line is read whole for.
func TestOrcaMarksOfALine(t *testing.T) {
	l := newOrcaLog(true, "orca_desktop")
	if !OrcaRollout(strings.NewReader(l.b.String())) {
		t.Error("a rollout of Orca's is not taken for one")
	}
	for _, other := range []*orcaLog{newOrcaLog(true, "codex-tui"), newOrcaLog(false, "orca")} {
		other.ask("What is orca_desktop?")
		if OrcaRollout(strings.NewReader(other.b.String())) {
			t.Errorf("another transcript is taken for a rollout of Orca's: %.80s", other.b.String())
		}
	}
	if OrcaRollout(strings.NewReader(strings.TrimSpace(l.b.String()))) {
		t.Error("a first line still being written is read")
	}
	c := newOrcaLog(false, "orca")
	c.ask("Why does it say \"entrypoint\":\"orca\" and \"tool_result\" here?")
	if !OrcaPrompt([]byte(c.b.String())) {
		t.Error("a prompt is not taken for one")
	}
	c = newOrcaLog(false, "orca")
	c.tool()
	if lines := strings.Split(c.b.String(), "\n"); OrcaPrompt([]byte(lines[1])) {
		t.Error("a tool's result is taken for a prompt")
	}
	c = newOrcaLog(false, "cli")
	c.ask("Why does it say \"entrypoint\":\"orca\" here?")
	if OrcaPrompt([]byte(c.b.String())) {
		t.Error("a prompt of another session is taken for one of Orca's")
	}
}
