package orcahost

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

// What people rely on when they take an Orca chat back to before one of their messages, with the files of its folder or
// without, held against random histories: messages with the same words, long ones a page cuts, a chat of many pages, a
// folder that changes by hand, checkpoints Orca does not have, another chat at work in the folder, an app that shows an
// older chat or its end only, something that happens between two of the bridge's calls, files that cannot be put back or
// only in part, and answers that get lost:
//
//  1. The answer is what happened. A success that names the files: the chat is back and so are they. One that does not:
//     the chat is back, and the files were not asked for. A refusal: nothing changed. An error after the chat went back
//     says that, and whether the files are as they were or partly put back. Only an answer Orca never gave leaves it open.
//  2. The chat goes back to before the very message the app shows, or not at all, also when another with the same words has
//     taken its place. An older app says only the words and the place: then to before the message in that place, if those
//     are its words. The app gets the message back whole, also when it knows it only as its page cut it.
//  3. The files are not touched unless asked for, and go back to what they were at that message or stay, but for the part
//     Orca says it could not undo.
//  4. Orca is not asked for the files without its word that it has them, and an Orca that cannot is never asked.
//  5. A rewind of what is there works.
func TestRapidOrcaRewind(t *testing.T) {
	fake := orcarttest.New(t)
	rapid.Check(t, func(rt *rapid.T) {
		m := newRewindMachine(rt, t, fake)
		rt.Repeat(map[string]func(*rapid.T){
			"say something":     m.say,
			"say something (2)": m.say,
			"the folder changes by hand": func(*rapid.T) {
				m.files = m.next()
			},
			"another chat in the folder": func(*rapid.T) { m.busy = !m.busy },
			"the chat works or stops":    func(*rapid.T) { m.works = !m.works },
			"a checkpoint goes":          m.forget,
			"the app reads the chat":     m.read,
			"rewind":                     m.rewind,
			"rewind (2)":                 m.rewind,
		})
		if bad := fake.Invalid(); len(bad) > 0 {
			rt.Fatalf("Orca's schema refused %v", bad)
		}
	})
}

// saidOnce is one message of the person's: its row and words, the state of the folder's files right before it, and why
// Orca cannot put those back ("": it can).
type saidOnce struct {
	id, text string
	files    int
	missing  string
}

// shownOnce is one as the app has it: its item, and the words a page shows of it.
type shownOnce struct {
	saidOnce
	item, words string
}

// rewindWords are what the person says. The last two look the same on a page, which cuts them.
var rewindWords = []string{"go on", "fix  it", "and the tests", "go on", "fix  it", longWords + "A", longWords + "B"}

var longWords = strings.Repeat("Every word of it counts. ", 1000)

// alikeOnPage: a page shows the two messages with the same words.
func alikeOnPage(a, b string) bool { return a == b || len(a) == len(longWords)+1 && len(a) == len(b) }

// partlyBack is the state of files Orca put back in part.
const partlyBack = -1

// rewindMachine is one chat of a fake Orca, its folder, and the app that shows it.
type rewindMachine struct {
	fake  *orcarttest.Fake
	j     *orcarttest.Journal
	b     *Bridge
	can   bool // Orca can put files back
	reach int  // how many rows back a rewind looks

	n               int
	said            []saidOnce
	app             []shownOnce // the end of the chat as the app read it last, and the history it read it in
	history         string
	epoch, appEpoch int // the journal starts a new one with a rewind, and uses its sequence numbers again
	files           int // each state of the folder has its number
	works, busy     bool
	restores        string // how putting the files back goes: all, none, some
	answers         map[string]any
	reads           int        // the pages read since the rewind was asked for
	between         func()     // happens once, before the second of them, Orca's word on the files, or the rewind (when)
	when            string     // …
	was             []saidOnce // the chat as Orca had it when the rewind reached it
	wasFiles        int        // and the files
	loses           int        // so many answers to the rewind get lost
}

func newRewindMachine(rt *rapid.T, t *testing.T, fake *orcarttest.Fake) *rewindMachine {
	m := &rewindMachine{fake: fake, j: orcarttest.NewJournal("epoch-0"), can: rapid.IntRange(0, 4).Draw(rt, "older Orca") > 0,
		answers: map[string]any{}, restores: "all", reach: orcaRewindPages * journalRows}
	caps := orcaisotest.ControlsCaps
	if m.can {
		caps = orcaisotest.FilesCaps
	}
	if short := rapid.SampledFrom([]int{0, 4, 7}).Draw(rt, "rows of a page"); short > 0 {
		m.j.Short(short)
		m.reach = orcaRewindPages * short
	}
	fake.Reset()
	fake.SetStatus(map[string]any{"capabilities": caps})
	fake.SetWorktrees(map[string]any{"worktreeId": "repo::/w/app", "path": "/w/app", "hostId": "local", "agents": []any{map[string]any{
		"paneKey": "structured-agent-session-chat-1:leaf", "agentType": "codex", "state": "done", "updatedAt": 1793850000000}}})
	fake.Handle("agentSession.options", func(map[string]any) any {
		return map[string]any{"current": map[string]any{}, "rewind": map[string]any{"supported": true}}
	})
	fake.Handle("agentSession.history", func(p map[string]any) any {
		if m.reads++; m.reads == 2 {
			m.happens("the second page")
		}
		return m.j.History(p)
	})
	fake.Handle("agentSession.rewindCheckpoint", m.checkpoint)
	fake.Handle("agentSession.rewind", m.goBack)
	m.b = listingBridge(t, fake)
	return m
}

func (m *rewindMachine) next() int { m.n++; return m.n }

func (m *rewindMachine) say(t *rapid.T) {
	missing := rapid.SampledFrom([]string{"", "", "", "", "no-checkpoint", "capture-failed", "checkpoint-unavailable", "non-git"}).Draw(t, "checkpoint")
	m.write(rapid.SampledFrom(rewindWords).Draw(t, "words"), missing)
	if rapid.Bool().Draw(t, "the agent changes files") {
		m.files = m.next()
	}
}

// write puts a message of the person's into the chat, and the agent's answer.
func (m *rewindMachine) write(text, missing string) {
	id := fmt.Sprintf("u-%d", m.next())
	m.said = append(m.said, saidOnce{id: id, text: text, files: m.files, missing: missing})
	m.j.Write(id, said("user", text))
	m.j.Write("answer-"+id, said("assistant", "Done."))
}

func (m *rewindMachine) forget(t *rapid.T) {
	if len(m.said) == 0 {
		t.Skip("nothing was said")
	}
	m.said[rapid.IntRange(0, len(m.said)-1).Draw(t, "which")].missing = "checkpoint-unavailable"
}

// read is the app reading the chat's last exchanges.
func (m *rewindMachine) read(t *rapid.T) {
	raw, _ := json.Marshal(map[string]any{"session_id": orcaStartHubID, "turns": rapid.IntRange(1, 6).Draw(t, "exchanges")})
	out, err := m.b.request(t.Context(), "session.items", raw)
	page, ok := out.(*itemsPage)
	if err != nil || !ok {
		t.Fatalf("the chat's page: %v, %v", out, err)
	}
	m.app, m.history, m.appEpoch = nil, page.History, m.epoch
	for _, it := range page.Items {
		if it.Role == "user" && it.Kind == proto.KindText {
			m.app = append(m.app, shownOnce{item: it.ID, words: it.Text})
		}
	}
	for i, one := range m.said[len(m.said)-len(m.app):] {
		m.app[i].saidOnce = one
		if it := (proto.Item{Text: m.app[i].words, FullSize: len(one.text)}); !strings.HasPrefix(one.text, transcript.Unclipped(it)) {
			t.Fatalf("the page shows %.60q for %.60q", it.Text, one.text)
		}
	}
}

func (m *rewindMachine) at(chat []saidOnce, id string) int {
	return slices.IndexFunc(chat, func(s saidOnce) bool { return s.id == id })
}

func (m *rewindMachine) happens(when string) {
	if act := m.between; act != nil && m.when == when {
		m.between = nil
		act()
		m.was, m.wasFiles = slices.Clone(m.said), m.files
	}
}

// back takes the chat back to before its message i.
func (m *rewindMachine) back(i int) {
	m.epoch++
	m.j.Rewind(m.said[i].id, fmt.Sprintf("epoch-%d", m.epoch))
	m.said = slices.Clone(m.said[:i])
}

// checkpoint is agentSession.rewindCheckpoint, goBack agentSession.rewind, as Orca 1.4.292 to 1.4.322 answer them (seen on
// an isolated runtime with a stand-in agent, #41193): an operation sent again gets the answer it had.
func (m *rewindMachine) checkpoint(p map[string]any) any {
	m.happens("the checkpoint")
	why := "no-checkpoint"
	if i := m.at(m.said, p["itemId"].(string)); i >= 0 {
		if why = m.said[i].missing; why == "" && m.busy {
			why = "workspace-busy"
		}
	}
	if why == "" {
		return map[string]any{"canRestoreFiles": true}
	}
	return map[string]any{"canRestoreFiles": false, "reason": why}
}

func (m *rewindMachine) goBack(p map[string]any) any {
	m.happens("the rewind")
	op := p["envelope"].(map[string]any)["clientOperationId"].(string)
	if m.answers[op] == nil {
		m.answers[op] = m.rewound(p["itemId"].(string), p["expectedEpoch"].(string), p["restoreFiles"] == true)
	}
	if m.loses--; m.loses >= 0 {
		return orcarttest.Drop{}
	}
	return m.answers[op]
}

func (m *rewindMachine) rewound(id, epoch string, files bool) any {
	refused := func(why string) any {
		return map[string]any{"ok": false, "refusal": map[string]any{"code": "agent_session_operation_invalid", "message": "agent_session_rewind:" + why}}
	}
	i := m.at(m.said, id)
	switch {
	case epoch != fmt.Sprintf("epoch-%d", m.epoch):
		return refused("stale-epoch")
	case i < 0:
		return refused("invalid-target")
	case m.works:
		return refused("busy")
	case files && m.busy:
		return refused("workspace-busy")
	case files && m.said[i].missing != "":
		return refused("checkpoint-unavailable")
	}
	value := map[string]any{"itemId": id, "epoch": "new"}
	if files {
		value["filesRestored"] = m.restores == "all"
		switch m.restores {
		case "all":
			m.files = m.said[i].files
		case "some":
			m.files, value["filesRollbackIncomplete"] = partlyBack, true
		}
	}
	m.back(i)
	return map[string]any{"ok": true, "value": value}
}

// meanwhile draws what happens while the bridge is at it.
func (m *rewindMachine) meanwhile(t *rapid.T) {
	m.when = rapid.SampledFrom([]string{"the second page", "the checkpoint", "the rewind"}).Draw(t, "before")
	switch rapid.SampledFrom([]string{"", "", "", "", "", "another chat works", "someone writes", "the checkpoints go", "it is rewound in Orca"}).Draw(t, "meanwhile") {
	case "another chat works":
		m.between = func() { m.busy = true }
	case "someone writes":
		m.between = func() { m.write("go on", "") }
	case "the checkpoints go":
		m.between = func() {
			for i := range m.said {
				m.said[i].missing = "checkpoint-unavailable"
			}
		}
	case "it is rewound in Orca":
		if len(m.said) > 0 {
			i := rapid.IntRange(0, len(m.said)-1).Draw(t, "to before")
			m.between = func() { m.back(i) }
		}
	}
}

func (m *rewindMachine) rewind(t *rapid.T) {
	if len(m.app) == 0 {
		t.Skip("the app shows no message")
	}
	i := rapid.IntRange(0, len(m.app)-1).Draw(t, "to before message")
	words := func(s shownOnce) string { return s.words }
	if rapid.IntRange(0, 2).Draw(t, "knows it whole") == 0 { // a caller that read the item, not a page
		words = func(s shownOnce) string { return s.text }
	}
	named, same := m.app[i], 1
	for _, later := range m.app[i+1:] {
		if words(later) == words(named) {
			same++
		}
	}
	restore := rapid.SampledFrom([]string{restoreCodeAndConversation, restoreCodeAndConversation, restoreConversation, ""}).Draw(t, "restore")
	files := restore == restoreCodeAndConversation
	m.restores = rapid.SampledFrom([]string{"all", "all", "none", "some"}).Draw(t, "putting the files back")
	m.loses = max(0, rapid.IntRange(-4, 2).Draw(t, "answers lost"))
	m.meanwhile(t)
	calm, lost := m.between == nil && m.loses == 0, m.loses
	ask := map[string]any{"session_id": orcaStartHubID, "prompt": words(named), "occurrence": same, "prompts_after": len(m.app) - 1 - i, "restore": restore}
	fresh := m.appEpoch == m.epoch && len(m.said) > 0 && m.app[len(m.app)-1].id == m.said[len(m.said)-1].id
	target := "" // the message it is about, if the chat has it
	switch place := len(m.said) - len(m.app) + i; rapid.IntRange(0, 2).Draw(t, "says which it shows") {
	case 0:
		ask["target_item_id"], ask["expected_history"] = named.item, m.history
		target = named.id
	case 1:
		ask["target_item_id"] = named.item
		fallthrough
	default:
		if place >= 0 && (m.said[place].text == words(named) || words(named) == named.words && alikeOnPage(m.said[place].text, named.text)) {
			target = m.said[place].id
		}
	}
	there := m.at(m.said, target)
	possible := there >= 0 && !m.works && 2*(len(m.said)-there) <= m.reach && (!files || m.can && !m.busy && m.said[there].missing == "")
	rewinds := m.fake.Count("agentSession.rewind")
	m.was, m.wasFiles, m.reads = slices.Clone(m.said), m.files, 0

	raw, _ := json.Marshal(ask)
	out, err := m.b.request(t.Context(), "session.rewind", raw)
	m.between, m.loses = nil, 0

	there = m.at(m.was, target)
	sameRow := func(a, b saidOnce) bool { return a.id == b.id }
	back := there >= 0 && slices.EqualFunc(m.said, m.was[:there], sameRow)
	if !back && !slices.EqualFunc(m.said, m.was, sameRow) {
		t.Fatalf("asked to go back to before %s, %d messages became %d", named.id, len(m.was), len(m.said))
	}
	if !files && m.files != m.wasFiles {
		t.Fatalf("the files changed from %d to %d, and nobody asked for that", m.wasFiles, m.files)
	}
	for _, asked := range m.fake.Params("agentSession.rewind")[rewinds:] {
		if _, names := asked["restoreFiles"]; names && (!m.can || !files) {
			t.Fatalf("Orca was asked for the files: %v", asked)
		}
	}
	if err == nil {
		var answer rewindReply
		raw, _ = json.Marshal(out)
		_ = json.Unmarshal(raw, &answer)
		if !back {
			t.Fatalf("%s to before %s answers %.200s, and the chat did not go back", restore, named.id, raw)
		}
		wanted := m.wasFiles
		if answer.CodeRestored {
			wanted = m.was[there].files
		}
		if answer.CodeRestored != files || m.files != wanted || answer.Prompt != m.was[there].text {
			t.Fatalf("%s to before %s answers %.200s; the files were %d and are %d, the message %.60q", restore, named.id, raw, m.wasFiles, m.files, m.was[there].text)
		}
		return
	}
	var re *rpc.Error
	if !errors.As(err, &re) {
		t.Fatalf("it answers %v, which says nothing of what happened", err)
	}
	var data chatErrorData
	_ = json.Unmarshal(re.Data, &data)
	switch {
	case re.Code == rewindFilesFailed:
		if !back || m.files != m.wasFiles {
			t.Fatalf("it says that only the files failed; the chat went back: %v, the files were %d and are %d", back, m.wasFiles, m.files)
		}
	case re.Code == rewindFailed && data.Reason == "orca_rewind_files_partly":
		if !back || m.files != partlyBack {
			t.Fatalf("it says that the files are partly back; the chat went back: %v, the files are %d", back, m.files)
		}
	case re.Code == rewindFailed && lost > 1: // Orca never said what it did
	case back || m.files != m.wasFiles:
		t.Fatalf("it answers %s (%s), and the chat went back: %v, the files were %d and are %d", re.Code, re.Message, back, m.wasFiles, m.files)
	}
	if calm && fresh && possible && (!files || m.restores == "all") {
		t.Fatalf("%s to before %s, which is there, answers %v", restore, named.id, err)
	}
	if files && m.can && calm && there >= 0 && fresh && m.was[there].missing != "" && m.fake.Count("agentSession.rewind") > rewinds {
		t.Fatalf("Orca was asked to rewind though it does not have the files (%s)", m.was[there].missing)
	}
}
