package orcahost

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func turn(state string) body { return body{"kind": "turn", "turnId": "t", "state": state} }

func command(name string, idle bool) body {
	b := said("user", "/"+name)
	b["command"] = body{"name": name, "idle": idle}
	return b
}

func byRun(text string) body {
	b := said("user", text)
	b["origin"] = "automation-run"
	return b
}

// replied is Orca's mark between a reply that was finished and what the agent went on to do in the same turn.
func replied() body {
	return body{"kind": "status", "text": "orca · reply-boundary", "providerFrame": body{"provider": "orca", "kind": "reply-boundary", "payload": body{"head": ""}}}
}

// blockCall and blockResult are a tool call and what it gave back as older rows hold them: in the agent's and the user's.
func blockCall() body {
	return body{"kind": "message", "role": "assistant", "blocks": []any{body{"type": "tool-call", "callId": "b", "name": "execute", "input": body{"command": "ls"}}}}
}

func blockResult() body {
	return body{"kind": "message", "role": "user", "blocks": []any{body{"type": "tool-result", "callId": "b", "output": "clean"}}}
}

// observed is when a journal's nth event was.
func observed(n int) time.Time { return time.UnixMilli(1_793_850_000_000 + int64(1000*n)).UTC() }

// How a chat came to rest: a turn's last words decide, and what stands after a quiet one is what the agent said last
// outside such turns.
func TestHowAChatEnded(t *testing.T) {
	const none = "NO_REPLY"
	picture := said("assistant", none)
	picture["blocks"] = append(picture["blocks"].([]any), body{"type": "image-ref", "path": "/w/app/chart.png"})
	step := called("c", "shell", `{"command":"ls"}`, "completed", ended("ok", 0))
	for _, c := range []struct {
		name     string
		rows     []body
		quiet    bool
		said     string
		at       int // the row the words are in
		answered bool
	}{
		{"nothing yet", nil, false, "", 0, false},
		{"words", []body{said("user", "Go"), turn("completed"), said("assistant", "Done.")}, false, "", 0, false},
		{"a run with nothing to say", []body{said("user", "Go"), turn("completed"), said("assistant", "Ship it?"), byRun("Look"), turn("completed"), said("assistant", none)}, true, "Ship it?", 3, false},
		{"what it said on the way counts for nothing", []body{said("user", "Go"), turn("completed"), said("assistant", "Done."), byRun("Look"), turn("completed"), said("assistant", "Looking."), step, said("assistant", none)}, true, "Done.", 3, false},
		{"nor does what its tools gave back, in a user row", []body{said("user", "Go"), turn("completed"), said("assistant", "Ship it?"), byRun("Look"), turn("completed"), said("assistant", "Looking."), blockCall(), blockResult(), said("assistant", none)}, true, "Ship it?", 3, false},
		{"several such turns", []body{said("user", "Go"), turn("completed"), said("assistant", "Done."), byRun("Look"), turn("completed"), said("assistant", "Looking."), said("assistant", none), byRun("Look"), turn("completed"), said("assistant", none)}, true, "Done.", 3, false},
		{"the owner wrote since", []body{said("user", "Go"), turn("completed"), said("assistant", "Ship it?"), said("user", "Yes"), turn("completed"), said("assistant", none)}, true, "Ship it?", 3, true},
		{"the first turn", []body{byRun("Look"), turn("completed"), said("assistant", none)}, true, "", 0, false},
		{"words after the marker", []body{said("user", "Go"), turn("completed"), said("assistant", none), step, said("assistant", "It broke.")}, false, "", 0, false},
		{"the marker under real words", []body{said("user", "Go"), turn("completed"), said("assistant", "It broke.\n\n"+none)}, false, "", 0, false},
		{"the marker beside a picture", []body{said("user", "Go"), turn("completed"), picture}, false, "", 0, false},
		{"the marker beside a page", []body{said("user", "Go"), turn("completed"), replyOf(none, latencyLine, none)}, false, "", 0, false},
		{"a page stood before it", []body{said("user", "Go"), turn("completed"), replyOf(latencyLine), byRun("Look"), turn("completed"), said("assistant", none)}, true, "Latency by region", 3, false},
		{"words and a page stood before it", []body{said("user", "Go"), turn("completed"), replyOf("Ship it?", latencyLine), byRun("Look"), turn("completed"), said("assistant", none)}, true, "Ship it?", 3, false},
		{"what stands had a marker under it", []body{said("user", "Go"), turn("completed"), said("assistant", "It broke.\n\n"+none), byRun("Look"), turn("completed"), said("assistant", none)}, true, "It broke.", 3, false},
		{"notes after it", []body{byRun("Look"), turn("completed"), said("assistant", none), status("bot-memory-updated", nil), status("automation-result", nil)}, true, "", 0, false},
		{"thinking and steps after it", []body{byRun("Look"), turn("completed"), said("assistant", none), said("reasoning", "Hm."), step}, true, "", 0, false},
		// A turn that ended without a word did not end quietly: something went wrong, or was stopped.
		{"a turn without a word", []body{byRun("Look"), turn("completed"), said("assistant", none), said("user", "Go"), turn("completed"), step}, false, "", 0, false},
		{"one that a task began", []body{byRun("Look"), turn("completed"), said("assistant", none), turn("completed"), step}, false, "", 0, false},
		{"two of them", []body{turn("completed"), turn("completed")}, false, "", 0, false},
		// Orca compacts a chat at rest by itself, and the owner can.
		{"compacted since", []body{byRun("Look"), turn("completed"), said("assistant", none), command("compact", true), status("bot-context", nil), turn("completed"), status("compaction", nil)}, true, "", 0, false},
		{"compacted after words", []body{said("user", "Go"), turn("completed"), said("assistant", "Done."), command("compact", false), turn("completed"), status("compaction", nil)}, false, "", 0, false},
		{"a command between", []body{said("user", "Go"), turn("completed"), said("assistant", "Done."), command("compact", false), turn("completed"), byRun("Look"), turn("completed"), said("assistant", none)}, true, "Done.", 3, false},
		{"a command with an answer", []body{command("review", false), turn("completed"), said("assistant", "Two problems.")}, false, "", 0, false},
		// The next turn has begun while the list still has the chat at rest.
		{"a turn just begun", []body{said("user", "Go"), turn("completed"), said("assistant", "Done."), byRun("Look"), turn("completed"), said("assistant", none), said("user", "And now?"), turn("running"), said("reasoning", "Hm.")}, true, "Done.", 3, true},
		// One turn can hold several replies.
		{"it went on and had nothing to add", []body{said("user", "Go"), turn("completed"), said("assistant", "It runs."), replied(), step, said("assistant", none)}, true, "It runs.", 3, false},
		{"it went on and had something to say", []body{said("user", "Go"), turn("completed"), said("assistant", none), replied(), step, said("assistant", "It broke.")}, false, "", 0, false},
		{"it went on without a word", []body{said("user", "Go"), turn("completed"), said("assistant", none), replied(), step}, true, "", 0, true},
		{"a message into the turn", []body{said("user", "Go"), turn("completed"), said("assistant", "Working on it."), said("user", "Hurry"), said("assistant", none)}, true, "Working on it.", 3, true},
		// An Orca that writes no turns, and what is nobody's message.
		{"without turns", []body{said("user", "Go"), said("assistant", "Done."), byRun("Look"), said("assistant", none)}, true, "Done.", 2, false},
		{"without turns, and no word yet", []body{byRun("Look"), said("assistant", none), said("user", "Go")}, false, "", 0, false},
		{"only Orca's context came since", []body{said("user", "Go"), turn("completed"), said("assistant", "Ship it?"), said("user", "[Orca: you have no live work now.]"), turn("completed"), said("assistant", none)}, true, "Ship it?", 3, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			chat := newPagedChat(t)
			for i, row := range c.rows {
				chat.j.Write(fmt.Sprintf("row-%d", i), row)
			}
			want := chatEnd{quiet: c.quiet, said: c.said, answered: c.quiet && c.answered}
			if c.at > 0 {
				want.at = observed(c.at)
			}
			for _, rows := range []int{200, 1} { // read at once, and row by row
				chat.j.Short(rows)
				got, err := (&chatJournal{c: chat.b.c, orca: pagedID}).end(t.Context())
				if got.answered = got.quiet && got.answered; err != nil || got != want {
					t.Errorf("%d rows a page: %+v, %v\n want %+v", rows, got, err, want)
				}
			}
		})
	}
}

// quietLocal is a node's side of a bridge that lists chats.
type quietLocal struct{ readLocal }

func (quietLocal) Preview(text string) string { return text }

// listing is a bridge over a fake Orca with one chat, and its row as the node gets it at each refresh.
type listing struct {
	*testing.T
	fake *orcarttest.Fake
	j    *orcarttest.Journal
	b    *Bridge
	chat orcarttest.Params
}

const listedID = "antigravity_1234abcd"

func newListing(t *testing.T, agent string) *listing {
	l := &listing{T: t, fake: orcaisotest.NewChats(t).Fake, j: orcarttest.NewJournal("ep-1"),
		chat: orcarttest.Params{"paneKey": "structured-agent-session-" + listedID + ":leaf", "agentType": agent, "state": "done", "updatedAt": 0}}
	l.fake.Handle("agentSession.history", func(p orcarttest.Params) any { return l.j.History(p) })
	l.b = NewBridge(&orcart.Client{MetaPath: l.fake.MetaPath}, nil, quietLocal{}, t.Logf)
	l.b.peer = rpc.New("test", io.Discard)
	l.b.bots.at, l.b.botsPoll = time.Now(), time.Hour
	return l
}

// row lists the chat again, changed as given, and returns its row and how often the journal was read for it.
func (l *listing) row(change orcarttest.Params) (proto.Session, int) {
	l.Helper()
	for k, v := range change {
		l.chat[k] = v
	}
	l.fake.SetWorktrees(orcarttest.Params{"worktreeId": "repo::/w/app", "path": "/w/app", "hostId": "local", "agents": []any{l.chat}})
	before := len(l.fake.Params("agentSession.history"))
	l.b.refresh(l.Context())
	var rows []proto.Session
	if err := json.Unmarshal([]byte(l.b.pushed), &rows); err != nil || len(rows) != 1 {
		l.Fatalf("rows %s, %v", l.b.pushed, err)
	}
	return rows[0], len(l.fake.Params("agentSession.history")) - before
}

// The row of a chat whose content is Orca's journal says that its latest turn had nothing to say, with what the agent
// said before it and what that still asks. The journal is read once each time the chat comes to rest, and not at all for
// a chat whose transcript is here, which the node reads.
func TestRowOfAChatThatEndedQuietly(t *testing.T) {
	l := newListing(t, "antigravity")
	at := func(updated int, state, last string) orcarttest.Params {
		return orcarttest.Params{"updatedAt": 1_793_860_000_000 + updated, "state": state, "lastAssistantMessage": last}
	}
	l.j.Write("u1", said("user", "Go"))
	l.j.Write("t1", turn("completed"))
	reply := l.j.Write("a1", said("assistant", "All merged. Ship it on Friday?"))
	if s, _ := l.row(at(1, "done", "All merged. Ship it on Friday?")); s.QuietEnd() || s.LastText != "All merged. Ship it on Friday?" || s.AsksRead || s.Status != proto.StatusDone {
		t.Fatalf("a turn with an answer: %+v", s)
	}
	l.j.Write("u2", byRun("Look around"))
	l.j.Write("t2", turn("running"))
	l.j.Write("a2", said("assistant", "Looking."))
	if s, _ := l.row(at(2, "working", "Looking.")); s.QuietEnd() || s.LastText != "Looking." {
		t.Fatalf("at work: %+v", s)
	}
	l.j.Write("a3", said("assistant", "NO_REPLY"))
	l.j.Write("t2", turn("completed"))
	quiet, _ := l.row(at(3, "done", ""))
	if !quiet.QuietEnd() || !quiet.SaidAt().Equal(observed(reply)) || quiet.LastText != "All merged. Ship it on Friday?" || quiet.Asks != "Ship it on Friday?" || !quiet.AsksRead ||
		quiet.Status != proto.StatusDone || !quiet.UpdatedAt.Equal(time.UnixMilli(1_793_860_000_003)) {
		t.Fatalf("a quiet end: %+v %+v", quiet, quiet.Hierarchy)
	}
	if again, reads := l.row(nil); reads != 0 || !again.QuietEnd() {
		t.Fatalf("listed again after %d reads of the journal: %+v", reads, again)
	}
	l.j.Write("u3", said("user", "Yes, Friday"))
	l.j.Write("t3", turn("completed"))
	l.j.Write("a4", said("assistant", "NO_REPLY"))
	if s, _ := l.row(at(4, "done", "NO_REPLY")); !s.QuietEnd() || s.Asks != "" || !s.AsksRead || s.LastText != "All merged. Ship it on Friday?" {
		t.Fatalf("the question was answered: %+v", s)
	}
	l.j.Write("u4", said("user", "And the notes?"))
	l.j.Write("t4", turn("completed"))
	l.j.Write("a5", said("assistant", "Written."))
	if s, _ := l.row(at(5, "done", "Written.")); s.QuietEnd() || !s.SaidAt().IsZero() || s.LastText != "Written." || s.AsksRead {
		t.Fatalf("an answer again: %+v", s)
	}
	if bad := l.fake.Invalid(); len(bad) > 0 {
		t.Fatalf("Orca's schema refused %v", bad)
	}

	claude := newListing(t, "claude")
	claude.fake.Handle("agentSession.history", func(p orcarttest.Params) any {
		reply := claude.j.History(p)
		reply["providerSession"] = orcarttest.Params{"key": "session_id", "id": orcaisotest.ChatUUID}
		return reply
	})
	claude.j.Write("a1", said("assistant", "NO_REPLY"))
	if s, reads := claude.row(at(1, "done", "")); s.QuietEnd() || reads != 1 { // the one is for the chat's provider session
		t.Fatalf("a chat with its transcript here, after %d reads: %+v", reads, s)
	}
}

// A journal that cannot be read says nothing of the chat's end. It is asked again after a while, not at every refresh.
func TestRowWhenTheJournalCannotBeRead(t *testing.T) {
	saved := orcaHeadRetry
	t.Cleanup(func() { orcaHeadRetry = saved })
	orcaHeadRetry = time.Hour
	l := newListing(t, "antigravity")
	l.j.Write("a1", said("assistant", "NO_REPLY"))
	broken := false
	l.fake.Handle("agentSession.history", func(p orcarttest.Params) any {
		if broken && p["limit"] != float64(1) { // the bridge's own read of the chat's head has one row
			return orcarttest.Refuse("agent_session_journal_unreadable", "x")
		}
		return l.j.History(p)
	})
	broken = true
	if s, _ := l.row(orcarttest.Params{"updatedAt": 1}); s.QuietEnd() || s.AsksRead {
		t.Fatalf("read from nothing: %+v", s)
	}
	broken = false
	if s, reads := l.row(nil); s.QuietEnd() || reads != 0 {
		t.Fatalf("asked again at once, %d reads: %+v", reads, s)
	}
	orcaHeadRetry = 0
	if s, _ := l.row(nil); !s.QuietEnd() {
		t.Fatalf("never asked again: %+v", s)
	}
}

// endModel is a chat as the one who takes part in it knows it: what the agent said last outside the turns that ended with
// nothing to say, and whether the latest did.
type endModel struct {
	j           *orcarttest.Journal
	rows        int
	turns       bool // this Orca writes a row for each turn
	quiet       bool
	stands      string
	at          time.Time
	answered    bool
	said, voice string // what the stretch being written said last, and whether that was words or the marker
	saidAt      time.Time
}

func (m *endModel) write(b body) time.Time {
	m.rows++
	return observed(m.j.Write(fmt.Sprintf("row-%d", m.rows), b))
}

// happens writes what goes on between one word of the agent's and the next.
func (m *endModel) happens(t *rapid.T) {
	for range rapid.IntRange(0, 3).Draw(t, "steps") {
		m.write(rapid.SampledFrom([]body{called("c", "shell", `{"command":"ls"}`, "completed"), said("reasoning", "NO_REPLY"), status("bot-memory-updated", nil),
			status("automation-result", nil), system(body{"type": "text", "text": "NO_REPLY"}), {"kind": "bot-item-note", "entries": []any{}}, said("assistant", " \n"), blockCall(), blockResult()}).Draw(t, "row"))
	}
}

// says writes what the agent says in a stretch, the last of it deciding.
func (m *endModel) says(t *rapid.T, words []string) {
	m.said, m.voice = "", ""
	for i, word := range words {
		m.happens(t)
		if word == "quiet" {
			m.write(said("assistant", rapid.SampledFrom([]string{"NO_REPLY", " **NO_REPLY**\n", "NO_REPLY.\n\nNO_REPLY"}).Draw(t, "marker")))
			m.voice = word
			continue
		}
		if rapid.IntRange(0, 5).Draw(t, "page") == 0 { // a page alone, with or without NO_REPLY around it
			m.said, m.voice = "Latency by region", word
			m.saidAt = m.write(said("assistant", rapid.SampledFrom([]string{latencyLine, "NO_REPLY\n" + latencyLine, latencyLine + "\nNO_REPLY"}).Draw(t, "page lines")))
			continue
		}
		m.said, m.voice = fmt.Sprintf("Words %d of row %d", i, m.rows), word
		m.saidAt = m.write(said("assistant", m.said+rapid.SampledFrom([]string{"", "\nNO_REPLY", "\n" + latencyLine, "\nNO_REPLY\n" + latencyLine}).Draw(t, "under them")))
	}
	m.happens(t)
}

// over closes a stretch: what it said last stands, a marker leaves what stood, and silence says nothing of either.
func (m *endModel) over(silence bool) {
	switch m.voice {
	case "quiet":
		m.quiet = true
	case "words":
		m.quiet, m.stands, m.at, m.answered = false, m.said, m.saidAt, false
	default:
		m.quiet = m.quiet && !silence
	}
}

func (m *endModel) turn(t *rapid.T) {
	who := rapid.SampledFrom([]string{"owner", "owner", "run", "agent", "nobody", "command"}).Draw(t, "who")
	if who == "nobody" && !m.turns {
		who = "run" // such an Orca shows only by a message that something began
	}
	switch who {
	case "owner":
		m.write(said("user", rapid.SampledFrom([]string{"Go on", "[Orca: you have no live work now.]\n\nGo on"}).Draw(t, "asks")))
		m.answered = true
	case "run":
		m.write(rapid.SampledFrom([]body{byRun("Look"), said("user", "[Orca sent this automation run. No person sent a new message.]\n\nLook")}).Draw(t, "run"))
	case "agent":
		b := said("user", "Yes")
		b["from"] = body{"kind": "agent", "senders": []any{body{"name": "Research bot"}}}
		m.write(b)
	case "command":
		m.write(command("compact", rapid.Bool().Draw(t, "by itself")))
	}
	if m.turns {
		if rapid.Bool().Draw(t, "context") {
			m.write(status("bot-context", nil))
		}
		m.write(turn("completed"))
	}
	voices := rapid.SliceOfN(rapid.SampledFrom([]string{"words", "quiet"}), 0, 3)
	m.says(t, voices.Draw(t, "says"))
	m.over(who != "command")
	for range rapid.IntRange(0, 2).Draw(t, "goes on") {
		if m.voice == "" {
			break // Orca marks the end of a reply only
		}
		m.write(replied())
		m.says(t, voices.Draw(t, "says then"))
		m.over(false)
	}
}

// However a chat went, and however few rows Orca gives at a time, its row says how it came to rest: that the agent's last
// words were that it has nothing to say, and then the last words it said outside such turns, when, and whether the owner
// wrote since.
func TestRapidHowAChatEnded(t *testing.T) {
	c, chats := newPagedChat(t), 0
	c.b.local = quietLocal{}
	rapid.Check(t, func(t *rapid.T) {
		chats++
		m := &endModel{j: orcarttest.NewJournal("ep-1"), turns: rapid.IntRange(0, 3).Draw(t, "Orca") > 0}
		m.j.Short(rapid.IntRange(1, 12).Draw(t, "rows a page"))
		chat := orcaChat{orca: fmt.Sprintf("chat_%d", chats), agent: "antigravity"}
		c.fake.SetJournal(chat.orca, m.j)
		for range rapid.IntRange(0, 12).Draw(t, "turns") {
			m.turn(t)
			chat.rev++
			if rapid.IntRange(0, 2).Draw(t, "listed") > 0 {
				continue
			}
			row := orcawire.SessionRow{Status: proto.StatusDone, LastText: "Orca's own"}
			c.b.putEnd(c.Context(), chat, &row)
			want := orcawire.SessionRow{Status: proto.StatusDone, LastText: "Orca's own"}
			if m.quiet {
				want.QuietEnd, want.AsksRead, want.SaidAt = true, true, m.at
				want.LastText = cmp.Or(m.stands, want.LastText)
			}
			if !reflect.DeepEqual(row, want) {
				t.Fatalf("the row says %+v\n want %+v", row, want)
			}
			if rest := c.b.rests[chat.orca]; m.quiet && m.stands != "" && rest.answered != m.answered {
				t.Fatalf("the owner wrote since: %t, want %t", rest.answered, m.answered)
			}
		}
	})
}

// A bot that watches something is woken all day and has nothing to say: what a chat's row costs when such a turn ended
// after n others like it, and when a turn ended with an answer.
func BenchmarkHowAChatEnded(b *testing.B) {
	for _, quiet := range []int{0, 1, 50} {
		b.Run(fmt.Sprintf("%d quiet turns", quiet), func(b *testing.B) {
			j := benchJournal()
			for i := range quiet {
				j.Write(fmt.Sprintf("run%d", i), byRun("Look at the inbox."))
				j.Write(fmt.Sprintf("turn%d", i), turn("completed"))
				for k := range 10 {
					id := fmt.Sprintf("q%d-%d", i, k)
					j.Write("tool:"+id, called(id, "shell", `{"command":"mail list"}`, "completed", ended(strings.Repeat("a line\n", 40), 0)))
				}
				j.Write(fmt.Sprintf("none%d", i), said("assistant", "NO_REPLY"))
			}
			bridge := benchBridge(b, j)
			b.ReportAllocs()
			for b.Loop() {
				end, err := (&chatJournal{c: bridge.c, orca: pagedID}).end(b.Context())
				if err != nil || end.quiet != (quiet > 0) || end.quiet && end.said == "" {
					b.Fatal(errors.Join(err, fmt.Errorf("%+v", end)))
				}
			}
		})
	}
}
