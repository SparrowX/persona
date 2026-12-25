//go:build orcaiso

package orcahost_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Persona with real bots (#41200): an isolated Orca (docs/operations/testing.md "Isolated Orca runtime (#17058)") that has
// two of them from its start, read and written through the bridge. A stand-in plays each bot's agent
// (orcaisotest.ChatAgent): no model, no account, no network. What the fake runtime says of bots is what we think Orca
// says; this is what it says.

type watchedPush struct {
	SessionID string       `json:"session_id"`
	History   string       `json:"history"`
	FromSeq   *int         `json:"from_seq,omitempty"`
	ToSeq     int          `json:"to_seq"`
	Items     []proto.Item `json:"items"`
}

// botsNode is the node's end of a bridge on real bots: the rows it was told, under which session each Orca chat is
// listed, the live pushes sent to watched chats, and the cards it was asked to show, each answered with what answers
// brings.
type botsNode struct {
	*bookBridgeLocal
	peer    *rpc.Peer
	answers chan proto.Resolution
	mu      sync.Mutex
	rows    []orcawire.SessionRow
	chats   map[string]string // Orca session → Persona session
	cards   []proto.Interaction
	watched map[string]bool
	pushes  []watchedPush
	open    map[string]map[string]proto.Item // Persona session → item ID → latest pushed item
}

func (n *botsNode) PublishChats(chats map[string]string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.chats = chats
}

func (n *botsNode) Watched(session string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.watched[session]
}

func (n *botsNode) setWatched(session string, on bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.watched == nil {
		n.watched = map[string]bool{}
	}
	if on {
		n.watched[session] = true
	} else {
		delete(n.watched, session)
	}
}

func (n *botsNode) pushedFor(session string) []watchedPush {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []watchedPush
	for _, p := range n.pushes {
		if p.SessionID == session {
			out = append(out, p)
		}
	}
	return out
}

func (n *botsNode) openItemsFor(session string) []proto.Item {
	n.mu.Lock()
	defer n.mu.Unlock()
	m := n.open[session]
	out := make([]proto.Item, 0, len(m))
	for _, it := range m {
		out = append(out, it)
	}
	slices.SortFunc(out, func(a, b proto.Item) int {
		if a.Seq != b.Seq {
			return a.Seq - b.Seq
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

// runBots runs the bridge on o's bots, with its reads far closer to each other than a node's.
func runBots(t *testing.T, o *orcaisotest.Runtime) *botsNode {
	t.Helper()
	bridgeEnd, nodeEnd := net.Pipe()
	n := &botsNode{
		bookBridgeLocal: &bookBridgeLocal{book: orca.OpenBook("")},
		peer:            rpc.New("n", nodeEnd),
		answers:         make(chan proto.Resolution, 4),
		watched:         map[string]bool{},
		open:            map[string]map[string]proto.Item{},
	}
	ctx, cancel := context.WithCancel(t.Context())
	n.peer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		var asked struct {
			Interaction proto.Interaction `json:"interaction"`
		}
		if method != "interaction.create" {
			return struct{}{}, nil
		}
		if err := json.Unmarshal(params, &asked); err != nil {
			return nil, err
		}
		n.mu.Lock()
		n.cards = append(n.cards, asked.Interaction)
		n.mu.Unlock()
		select {
		case answer := <-n.answers:
			return answer, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	n.peer.OnEvent = func(event string, params json.RawMessage) {
		switch event {
		case "runtime.sessions":
			var push struct {
				Sessions []orcawire.SessionRow `json:"sessions"`
			}
			if json.Unmarshal(params, &push) == nil {
				n.mu.Lock()
				n.rows = push.Sessions
				n.mu.Unlock()
			}
		case "session.items":
			var push watchedPush
			if json.Unmarshal(params, &push) == nil {
				n.mu.Lock()
				n.pushes = append(n.pushes, push)
				if n.open[push.SessionID] == nil {
					n.open[push.SessionID] = map[string]proto.Item{}
				}
				for _, it := range push.Items {
					n.open[push.SessionID][it.ID] = it
				}
				n.mu.Unlock()
			}
		}
	}
	served, ran := make(chan error, 1), make(chan error, 1)
	go func() { served <- n.peer.Serve(ctx, nodeEnd) }()
	go func() {
		const poll, bots = 50 * time.Millisecond, 200 * time.Millisecond
		ran <- orcahost.NewBridge(o.Client, bridgeEnd, n, t.Logf).Run(ctx, "test", "inst", poll, poll, bots)
	}()
	t.Cleanup(func() {
		cancel()
		_ = bridgeEnd.Close()
		_ = nodeEnd.Close()
		<-ran
		<-served
	})
	return n
}

// chat is the row of the chat called name.
func (n *botsNode) chat(name string) orcawire.SessionRow {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, row := range n.rows {
		if row.Title == name {
			return row
		}
	}
	return orcawire.SessionRow{}
}

func (n *botsNode) asked() []proto.Interaction {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.cards)
}

// Two bots whose names have no Latin letters, so that Orca calls their folders "bot" and "bot-2" and both of their Home
// Chats "Home": each is told apart by its name (#41187). One runs a command and answers, and the chat has the command
// with what it printed (#41189); the other has nothing to say, written in pieces while its chat is watched (#41190,
// #41424), and nobody takes that for an answer. The roster says what each does and needs (#41188). A question to the
// owner is one card; its answer leaves the bot's row at once (#41584), reaches the bot's chat once, and the card stays
// away until the bot asks something new (#41191).
func TestOrcaIsolatedBots(t *testing.T) {
	const helperID, checkerID = "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	const helperName, checkerName = "Помощник", "Ελεγκτής"
	o := orcaisotest.Start(t, orcaisotest.WithBots(orcaisotest.Bot{ID: helperID, Name: helperName, Agent: "grok", Folder: "bot"},
		orcaisotest.Bot{ID: checkerID, Name: checkerName, Agent: "omp", Folder: "bot-2", Paused: true}))
	helper, checker := o.ChatAgent(t, "grok", false), o.ChatAgent(t, "omp", false)
	o.OpenHome(t, helperID)
	checkerOrca := o.OpenHome(t, checkerID)
	n := runBots(t, o)
	within := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); !ok(); <-time.After(20 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("no %s; the bots got %q and %q", what, helper.Got(), checker.Got())
			}
		}
	}
	within("Home Chat of each bot under its name", func() bool {
		return n.chat(helperName).SpaceName == helperName && n.chat(checkerName).SpaceName == checkerName
	})
	helperChat, checkerChat := string(n.chat(helperName).SessionID), string(n.chat(checkerName).SessionID)

	call := func(method string, params map[string]any, out any) {
		t.Helper()
		var refused *rpc.Error
		if err := n.peer.Call(t.Context(), method, params, out); errors.As(err, &refused) {
			t.Fatalf("%s %v: %s %s %s", method, params, refused.Code, refused.Message, refused.Data)
		} else if err != nil {
			t.Fatalf("%s: %v", method, err)
		}
	}
	send := func(session, text string) {
		t.Helper()
		call("session.send", map[string]any{"session_id": session, "text": text, "client_msg_id": "m-" + text}, nil)
	}
	got := func(a *orcaisotest.ChatAgent, words string) string {
		t.Helper()
		message := ""
		within("message with "+words, func() bool {
			for _, m := range a.Got() {
				if strings.Contains(m, words) {
					message = m
				}
			}
			return message != ""
		})
		return message
	}
	items := func(session string) []proto.Item {
		t.Helper()
		var page struct {
			Items []proto.Item `json:"items"`
		}
		call("session.items", map[string]any{"session_id": session, "limit": 200}, &page)
		return page.Items
	}
	var roster orcahost.BotRoster
	bot := func(id string) proto.OrcaBot {
		t.Helper()
		n.mu.Lock()
		chats := n.chats
		n.mu.Unlock()
		all, err := roster.Read(t.Context(), o.Client, chats, n.BotQuestions())
		if err != nil || !all.Running || len(all.Bots) != 2 {
			t.Fatalf("roster %+v, %v", all, err)
		}
		return all.Bots[slices.IndexFunc(all.Bots, func(b proto.OrcaBot) bool { return string(b.BotID) == id })]
	}

	// A turn with a command.
	send(helperChat, "What is in the folder?")
	got(helper, "What is in the folder?")
	within("bot at work", func() bool { return bot(helperID).State == proto.OrcaBotStateWorking })
	helper.Reply(t, "One file, the notes.", orcaisotest.Tool{Command: "ls -la", Output: "notes.md"})
	within("answer of the bot at rest", func() bool {
		b := bot(helperID)
		return b.LastSaid == "One file, the notes." && b.State == proto.OrcaBotStateIdle
	})
	if b := bot(helperID); string(b.SessionID) != helperChat || b.Paused || b.NeedsYou != 0 {
		t.Fatalf("the bot at rest: %+v", b)
	}
	var ran, printed, said bool
	for _, it := range items(helperChat) {
		raw, _ := json.Marshal(it)
		ran = ran || it.Kind == proto.KindToolUse && strings.Contains(string(raw), "ls -la")
		printed = printed || it.Kind == proto.KindToolResult && strings.Contains(string(raw), "notes.md")
		said = said || it.Kind == proto.KindText && it.Role == "assistant" && it.Text == "One file, the notes."
	}
	if !ran || !printed || !said {
		t.Errorf("the chat has the command: %v, what it printed: %v, the answer: %v", ran, printed, said)
	}

	// A turn with nothing to say, of a paused bot, written in pieces while its chat is open (session.watch, #41424).
	n.setWatched(checkerChat, true)
	call("session.watch", map[string]any{"session_id": checkerChat}, nil)
	send(checkerChat, "Anything new?")
	got(checker, "Anything new?")
	checker.Say(t, "NO")
	partialSeq := int64(0)
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); <-time.After(25 * time.Millisecond) {
		page, err := o.Client.History(t.Context(), checkerOrca, "", 20)
		if err != nil {
			continue
		}
		for _, row := range page.Items {
			if row.Body.Kind == "message" && row.Body.Role == "assistant" {
				for _, blk := range row.Body.Blocks {
					if blk.Type == "text" && blk.Text == "NO" {
						partialSeq = row.Sequence
						break
					}
				}
			}
		}
		if partialSeq > 0 {
			break
		}
	}
	sawPartialNO := false
	if partialSeq > 0 {
		for end := time.Now().Add(2 * time.Second); time.Now().Before(end); <-time.After(25 * time.Millisecond) {
			for _, p := range n.pushedFor(checkerChat) {
				for _, it := range p.Items {
					if it.Role == "assistant" && it.Text == "NO" {
						sawPartialNO = true
					}
				}
				if p.ToSeq >= int(partialSeq) && sawPartialNO {
					break
				}
			}
			if sawPartialNO {
				break
			}
		}
	}
	t.Logf("open-chat chunked quiet reply: Orca wrote partial NO at seq=%d, session.watch pushed partial NO=%v", partialSeq, sawPartialNO)
	checker.Reply(t, "_REPLY")
	within("paused bot at rest", func() bool {
		return bot(checkerID).State == proto.OrcaBotStateIdle && n.chat(checkerName).Status == proto.StatusDone && len(items(checkerChat)) > 1
	})
	finalLive := int64(0)
	if page, err := o.Client.History(t.Context(), checkerOrca, "", 20); err == nil {
		finalLive = page.Live
	}
	if finalLive > 0 {
		within("open chat catches up to finished quiet reply", func() bool {
			for _, p := range n.pushedFor(checkerChat) {
				if int64(p.ToSeq) >= finalLive {
					return true
				}
			}
			return false
		})
	}
	call("session.unwatch", map[string]any{"session_id": checkerChat}, nil)
	n.setWatched(checkerChat, false)
	if page, err := o.Client.History(t.Context(), checkerOrca, "", 20); err == nil {
		raw, _ := json.Marshal(page.Items)
		t.Logf("checker raw journal rows after quiet reply: %s", raw)
	}
	if raw, err := json.Marshal(n.pushedFor(checkerChat)); err == nil {
		t.Logf("checker session.items pushes: %s", raw)
	}
	hasQuiet := false
	for _, it := range n.openItemsFor(checkerChat) {
		if it.Role == "assistant" && it.CodexHeartbeatQuiet {
			hasQuiet = true
		}
		if it.Role == "assistant" && !it.Withdrawn && !it.CodexHeartbeatQuiet && (it.Text == "NO" || strings.Contains(it.Text, "NO_REPLY")) {
			t.Errorf("open chat still shows %+v after quiet reply ended", it)
		}
	}
	if !hasQuiet {
		t.Errorf("open chat did not receive the quiet-reply replacement for the chunked NO_REPLY turn")
	}
	if b := bot(checkerID); !b.Paused || b.LastSaid != "" {
		t.Errorf("the paused bot: %+v", b)
	}
	if words := n.chat(checkerName).LastText; strings.Contains(words, "NO_REPLY") || words == "NO" {
		t.Errorf("the row says %q", words)
	}
	for _, it := range items(checkerChat) {
		if strings.Contains(it.Text, "NO_REPLY") || (it.Role == "assistant" && it.Text == "NO") {
			t.Errorf("the chat shows %s %q", it.Role, it.Text)
		}
	}

	// A question of the bot's, asked with Orca's own CLI from its chat.
	const question = "Publish the 2.4 notes today?"
	o.OrcaAs(t, helper, "bot", "item", "add", "--title", "Publish the 2.4 notes", "--status", "in-progress")
	o.OrcaAs(t, helper, "bot", "item", "set", "1", "--status", "needs-you", "--comment", "The notes are drafted.",
		"--ask", question, "--option", "Publish now | They go out with the build", "--option", "Wait for Monday")
	within("card for the question", func() bool { return len(n.asked()) == 1 })
	card := n.asked()[0]
	if string(card.SessionID) != helperChat || len(card.Questions) != 1 || !strings.Contains(card.Questions[0].Question, question) ||
		len(card.Questions[0].Options) != 2 || card.Questions[0].Options[1].Label != "Wait for Monday" {
		t.Fatalf("the card %+v", card)
	}
	if b := bot(helperID); b.NeedsYou != 1 || b.Ask != question {
		t.Errorf("the bot that asks: %+v", b)
	}
	n.answers <- proto.Resolution{Answers: map[string]string{card.Questions[0].Question: "Wait for Monday"}}
	if words := got(helper, "Wait for Monday"); !strings.Contains(words, question) || !strings.Contains(words, "Publish the 2.4 notes") {
		t.Errorf("the answer reads %q", words)
	}
	// #41584: an answered question leaves the bot's row at once, while Orca still lists the item as needs-you.
	within("answered question leaves the bot's row at once", func() bool {
		b := bot(helperID)
		return b.NeedsYou == 0 && b.Ask == ""
	})
	if raw, err := o.Client.BotItems(t.Context(), proto.OrcaRef(helperID), proto.OrcaItemNeedsYou); err != nil || len(raw.Items) != 1 {
		t.Errorf("expected Orca to still list item 1 as needs-you before the bot clears it: %+v, %v", raw, err)
	}
	helper.Reply(t, "Then on Monday.")
	within("reply to the answer", func() bool { return bot(helperID).LastSaid == "Then on Monday." }) // several reads of an item that still waits
	o.OrcaAs(t, helper, "bot", "item", "set", "1", "--status", "in-progress")
	within("bot that needs nothing", func() bool { return bot(helperID).NeedsYou == 0 })
	if cards := n.asked(); len(cards) != 1 {
		t.Errorf("%d cards for one question", len(cards))
	}
	times := 0
	for _, m := range helper.Got() {
		times += strings.Count(m, "Wait for Monday")
	}
	if times != 1 {
		t.Errorf("the answer reached the bot %d times: %q", times, helper.Got())
	}
	o.OrcaAs(t, helper, "bot", "item", "set", "1", "--status", "needs-you", "--ask", "And tell the team?", "--option", "Yes", "--option", "No")
	within("card for the next question", func() bool { return len(n.asked()) == 2 })
	within("bot asks the next question on its row", func() bool {
		b := bot(helperID)
		return b.NeedsYou == 1 && b.Ask == "And tell the team?"
	})
}
