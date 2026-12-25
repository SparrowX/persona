package orcahost

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Property test of an open chat (bridge_follow.go). The real bridge follows a journal that keeps Orca's rules
// (orcarttest.Journal) for a hub that passes on what it is told, to apps that open the chat at any moment, only take what
// is pushed, and leave. What the chat has to show is stated by what wrote it (journalModel), never by how it is read:
//
//   - After every look, every app shows the chat from where it began, as it is now: nothing missing, twice or out of order,
//     and no step lost from a fold. That is what opening it then shows. It holds through rows written again, with a change
//     or without, replies cut anywhere while they are written, also in the line that asks for a page, messages Orca moves,
//     events it forgot, a rewind or a cleared context, reads that fail, Orca restarting, the hub or the node being away in
//     between, and others who open the chat or leave it.
//   - Each push goes on from the one before, over all of that. An app that takes them all has nothing to ask for, and only a
//     rewind or a cleared context has it read the chat anew.
//   - A look at a chat in which nothing happened since the last one pushes nothing.

// liveModel is a chat, the bridge that follows it, and everybody who has it open.
type liveModel struct {
	*journalModel
	b     *Bridge
	node  *toNode
	r     journalReads
	o     *openChat // nil: the hub does not watch the chat
	now   time.Time
	epoch int
	held  []string // messages Orca holds
	given []string // messages the agent has and did not answer to
	paged *pagedReply

	// What the hub was told last (server/internal/hub, Machine.lastSeq and .lastHistory), and whether the node has a hub.
	since   int
	history string
	here    bool
	onFrom  int // where the next push has to go on from; -1: anywhere
	apps    []*liveApp
}

// liveApp is an app that has the chat open.
type liveApp struct {
	*modelApp
	history string
}

// send has somebody send a message. The chat shows it once the agent gets it, or never will.
func (m *liveModel) send() {
	name := m.next("q")
	m.j.Submit(name, said("user", name))
	m.held = append(m.held, name)
}

// pagedReply is a reply with pages in it, and how much of it the journal has: Orca writes a piece of a reply, and the whole
// of it once it is finished. Until then other rows may come after it.
type pagedReply struct {
	row   *modelRow
	lines []visualLine
	at    int // how many bytes
}

func (r *pagedReply) text() string {
	lines := []string{}
	for _, line := range r.lines {
		lines = append(lines, line.text)
	}
	return strings.Join(lines, "\n")
}

// writes puts the reply's first at bytes in the journal. A line is the page it asks for once it is whole, and words before.
func (m *liveModel) writes(r *pagedReply, at int) {
	r.at, r.row.pages = at, nil
	var words []string
	for _, line := range r.lines {
		switch {
		case at >= len(line.text) && line.page != "":
			r.row.pages = append(r.row.pages, line.page)
		case at > 0:
			words = append(words, line.text[:min(at, len(line.text))])
		}
		at -= len(line.text) + 1
	}
	r.row.kind, r.row.name = "pages", strings.Join(words, "\n")
	if r.row.name == "NO_REPLY" { // whole, and all there is: until then its first letters are words
		r.row.kind, r.row.name = "quiet end", ""
	}
	b := said("assistant", r.text()[:r.at])
	if r.row.place > 0 {
		r.row.late = r.row.late || m.questions >= r.row.asked+2
		m.j.Write(r.row.id, b)
		return
	}
	m.add(r.row, b)
}

// replies has the agent begin a reply with pages, go on with the one it has begun, or Orca write that again as it is.
func (m *liveModel) replies(t *rapid.T) {
	if m.paged == nil {
		r := &pagedReply{row: &modelRow{id: m.next("paged"), kind: "pages"}}
		lines := rapid.IntRange(0, 4).Draw(t, "lines")
		if lines == 0 { // nothing to say
			r.lines = []visualLine{{text: "NO_REPLY"}}
		}
		for range lines {
			line := visualLine{text: m.next("words")}
			if rapid.IntRange(0, 2).Draw(t, "page") > 0 {
				line.page = m.next("p") + ".html"
				line.text = `::orca-visual{file="` + line.page + `" title="Latency"}`
			}
			r.lines = append(r.lines, line)
		}
		m.paged = r
	}
	r := m.paged
	at := len(r.text())
	if rapid.Bool().Draw(t, "a piece") {
		at = rapid.IntRange(max(r.at, 1), at).Draw(t, "bytes")
	}
	for strings.ContainsRune(" \n", rune(r.text()[at-1])) {
		at++ // no piece ends on a blank: an app shows none there
	}
	if m.writes(r, at); at == len(r.text()) && rapid.Bool().Draw(t, "finished") {
		m.paged = nil
	}
}

func (m *liveModel) settle(place int, name string) {
	m.held = slices.DeleteFunc(m.held, func(h string) bool { return h == name })
	m.questions++
	m.rows = append(m.rows, &modelRow{id: "orca:" + name, place: place, asked: m.questions, kind: "question", name: name, owners: true})
}

// rewind puts the chat back to before one of its questions; before the first one, it is a chat whose context was cleared.
func (m *liveModel) rewind(t *rapid.T) {
	questions := slices.DeleteFunc(slices.Clone(m.rows), func(r *modelRow) bool { return r.kind != "question" })
	if len(questions) == 0 || len(m.held) > 0 {
		return
	}
	to := rapid.SampledFrom(questions).Draw(t, "to before")
	m.epoch++
	m.j.Rewind(to.id, fmt.Sprintf("ep-%d", m.epoch))
	at := slices.Index(m.rows, to)
	gone := m.rows[at:]
	m.rows, m.questions, m.given, m.paged = m.rows[:at], to.asked-1, nil, nil
	for _, r := range m.rows { // an edit from before it, whose change was written after it
		if slices.ContainsFunc(gone, func(row *modelRow) bool { return row.id == changeID(r.name, "/w/app/main.go") }) {
			r.change = ""
		}
	}
}

// watch is the hub's session.watch, from where it was told of the chat last.
func (m *liveModel) watch() {
	m.o, m.onFrom = m.b.opened(m.r.ctx, openedID, orcaWatchParams{SinceSeq: m.since, History: m.history}, func() {}), -1
}

// opens has one more app open the chat: it reads the newest page, and is told what happens from then on.
func (m *liveModel) opens(t *rapid.T) {
	t.Helper()
	got, err := m.b.request(m.r.ctx, "session.items", json.RawMessage(`{"session_id":"`+openedID+`","turns":2}`))
	if err != nil {
		t.Fatal(err)
	}
	m.hands(t)
	page := *got.(*itemsPage)
	a := &liveApp{&modelApp{r: m.r}, page.History}
	a.begins(page)
	page.Items = transcript.FoldWorkLatest(page.Items)
	a.take(page)
	if m.apps = append(m.apps, a); m.o == nil {
		m.watch()
	}
}

// look looks at the chat once, a while later.
func (m *liveModel) look(t *rapid.T) {
	t.Helper()
	if m.o == nil {
		return
	}
	m.now = m.now.Add(time.Duration(rapid.IntRange(1, 9000).Draw(t, "ms")) * time.Millisecond)
	m.b.look(m.r.ctx, m.o, m.now)
}

// hands gives the hub, and it the apps, what was pushed.
func (m *liveModel) hands(t *rapid.T) {
	t.Helper()
	for _, p := range m.node.take() {
		if !m.here {
			continue // nobody hears it
		}
		if p.FromSeq == nil || p.ToSeq < *p.FromSeq || p.MoreAfter || p.History == m.history && m.onFrom >= 0 && *p.FromSeq != m.onFrom {
			t.Fatalf("a push that has to go on from %d of %s: %+v", m.onFrom, m.history, p)
		}
		if p.History != m.history || p.ToSeq > m.since {
			m.since = p.ToSeq
		}
		m.history, m.onFrom = p.History, p.ToSeq
		for _, a := range m.apps {
			m.takes(t, a, p)
		}
	}
}

// takes is what every app does with a push (docs/protocol/protocol.md "Continuity of items").
func (m *liveModel) takes(t *rapid.T, a *liveApp, p itemsPush) {
	t.Helper()
	if p.History != a.history { // it reads the chat anew
		*a = liveApp{openModelApp(t, m.r), p.History}
		return
	}
	if *p.FromSeq > a.to {
		t.Fatalf("an app that has the chat up to %d gets %+v: it missed something", a.to, p)
	}
	p.ToSeq = max(p.ToSeq, a.to)
	// While older pages are not loaded, an item from before the app's first is left to its own page.
	p.Items = slices.DeleteFunc(slices.Clone(p.Items), func(it proto.Item) bool { return it.Seq < a.from })
	a.catchUp(p.itemsPage)
}

// settled looks at the chat until nothing is new, which is after one look, and checks what everybody shows.
func (m *liveModel) settled(t *rapid.T) {
	t.Helper()
	m.look(t)
	m.hands(t)
	if !m.here {
		return
	}
	for _, a := range m.apps {
		a.shows(t, m.journalModel)
	}
	m.look(t)
	if again := m.node.take(); len(again) != 0 {
		t.Fatalf("nothing happened since, and it pushes %+v", again)
	}
}

func TestRapidAnOpenChatShowsWhatWasWritten(t *testing.T) {
	c, chats := newPagedChat(t), 0
	rapid.Check(t, func(t *rapid.T) {
		chats++
		chat := fmt.Sprintf("live_%d", chats)
		m := &liveModel{journalModel: &journalModel{j: orcarttest.NewJournal("ep-1")}, node: &toNode{came: make(chan struct{}, 1)},
			now: time.Unix(1_800_000_000, 0), epoch: 1, here: true}
		m.j.Short(rapid.IntRange(1, 40).Draw(t, "rows a page"))
		c.fake.SetJournal(chat, m.j)
		starts := func() { // a node with a bridge that knows nothing yet
			m.b = NewBridge(&Runtime{MetaPath: c.fake.MetaPath}, nil, &watchLocal{}, c.Logf)
			m.b.peer, m.b.orcaOf, m.b.now = rpc.New("o", m.node), map[string]string{openedID: chat}, func() time.Time { return m.now }
			m.r = journalReads{ctx: c.Context(), b: m.b, chat: chat}
			for _, a := range m.apps {
				a.r = m.r
			}
			m.o = nil
		}
		starts()
		comes := func(t *rapid.T) { // the hub is there, and asks for the chat if somebody has it open
			if m.here = true; m.o != nil {
				m.b.ends(m.o)
			}
			if m.o = nil; len(m.apps) == 0 {
				return
			}
			if m.watch(); m.since > 0 {
				m.onFrom = m.since
				return
			}
			for _, a := range m.apps { // the hub was told nothing yet: what an app missed it notices by itself
				if now := openModelApp(t, m.r); a.history == m.o.history {
					a.keepUp(t)
				} else {
					*a = liveApp{now, m.o.history}
				}
			}
		}
		t.Repeat(map[string]func(*rapid.T){
			"the chat goes on": func(t *rapid.T) {
				for range rapid.IntRange(1, 6).Draw(t, "times") {
					m.goOn(t)
				}
				m.settled(t)
			},
			"it goes on, and nobody has looked yet": func(t *rapid.T) { m.goOn(t) },
			"the agent shows a page": func(t *rapid.T) {
				m.replies(t)
				m.settled(t)
			},
			"it writes on a page, and nobody has looked yet": m.replies,
			"somebody sends a message": func(t *rapid.T) {
				m.send()
				m.settled(t)
			},
			"the agent gets one": func(t *rapid.T) {
				if len(m.held) == 0 {
					return
				}
				name := m.held[0]
				m.settle(m.j.HandOver(name), name)
				m.given = append(m.given, name)
				m.settled(t)
			},
			"the agent never gets one": func(t *rapid.T) {
				if len(m.held) == 0 {
					return
				}
				name := rapid.SampledFrom(m.held).Draw(t, "which")
				m.settle(m.j.Reject(name), name)
				m.settled(t)
			},
			"the agent takes one it got": func(t *rapid.T) {
				if len(m.given) == 0 {
					return
				}
				m.j.Accept(m.given[0])
				m.given = m.given[1:]
				m.settled(t)
			},
			"the chat is rewound or cleared": func(t *rapid.T) {
				m.rewind(t)
				m.settled(t)
			},
			"Orca forgets what happened": func(t *rapid.T) { m.j.Forget() },
			"reads fail": func(t *rapid.T) {
				var reads atomic.Int32
				reads.Store(int32(rapid.IntRange(0, 4).Draw(t, "after")))
				func() {
					c.fake.Handle("agentSession.history", func(p orcarttest.Params) any {
						if p["sessionId"] == chat && reads.Add(-1) < 0 {
							return orcarttest.Fail{Code: "runtime_busy"}
						}
						return m.j.History(p)
					})
					defer c.fake.Handle("agentSession.history", nil) // also when rapid stops here: the next chat has a journal of its own
					m.look(t)
				}()
				m.hands(t)
			},
			"Orca restarts": func(t *rapid.T) {
				token := fmt.Sprintf("token-%d", rapid.IntRange(0, 9).Draw(t, "token"))
				func() {
					c.fake.Stop()
					defer func() { // also when the look fails: the next chat needs it
						if err := c.fake.Restart(token); err != nil {
							t.Fatal(err)
						}
					}()
					m.look(t)
				}()
				m.settled(t)
			},
			"an app opens it": func(t *rapid.T) {
				if m.here {
					m.opens(t)
					m.settled(t)
				}
			},
			"an app leaves": func(t *rapid.T) {
				if len(m.apps) == 0 {
					return
				}
				i := rapid.IntRange(0, len(m.apps)-1).Draw(t, "which")
				if m.apps = slices.Delete(m.apps, i, i+1); len(m.apps) == 0 && m.o != nil {
					m.b.unwatch(openedID)
					m.o = nil
				}
			},
			"an app scrolls back": func(t *rapid.T) {
				if m.settled(t); len(m.apps) > 0 && m.here {
					a := rapid.SampledFrom(m.apps).Draw(t, "which")
					a.scrollBack(t, rapid.IntRange(1, 3).Draw(t, "turns"))
					a.shows(t, m.journalModel)
				}
			},
			"the hub is gone": func(t *rapid.T) { // what is pushed before the node knows is lost
				m.here = false
				m.look(t)
				if m.hands(t); m.o != nil {
					m.b.ends(m.o)
					m.o = nil
				}
			},
			"the hub is back": func(t *rapid.T) {
				comes(t)
				m.settled(t)
			},
			"the node restarts": func(t *rapid.T) {
				starts()
				comes(t)
				m.settled(t)
			},
		})
		comes(t)
		m.settled(t)
	})
}
