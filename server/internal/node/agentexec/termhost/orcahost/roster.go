package orcahost

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/agents"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
	"github.com/nwverse/persona/server/internal/wireids"
)

// What Agents → Bots shows of the computer's bots (docs/integrations/orca.md "Bots found on a computer", #41188):
// agentbot.roster's answer (BotRoster), and when the manager is told to read it again (Bridge.tellBots, tellItems).

// BotRoster answers agentbot.roster from the computer's local Orca: bots.roster for the bots and what each is for,
// bots.list for their Home Chats and what waits on the owner, worktree.ps for what their chats are doing. A current Orca
// is asked for all of that in one call each; one without bots.list is asked for each bot's chats and items. Two things
// always take a call per bot, so what they said is remembered. How many items it has open: its items are read again
// while some wait on the owner, once one of its chats has done something or its Home Chat is another one, and after
// botItemsKeep. What it said before a reply without words: its Home Chat's history is read once for each such change.
// The zero value is ready.
type BotRoster struct {
	mu    sync.Mutex
	items map[proto.OrcaRef]botItemsRead
	words map[proto.OrcaRef]botWordsRead
}

// botItemsRead is what a bot's items said when they were last read: how many waited on the owner, as Orca counts them,
// and were open. home and changed are its Home Chat then, and the newest change among its chats.
type botItemsRead struct {
	at            time.Time
	waiting, open int
	home          proto.OrcaRef
	changed       int64
}

// botItemsKeep: an item its owner closes in Orca, or an event does, moves none of the bot's chats. It is counted anew
// after this at the latest.
const botItemsKeep = 2 * time.Minute

// botWordsRead is the newest reply with words that a Home Chat's history held, and the chat and its newest change then.
type botWordsRead struct {
	chat  string
	rev   int64
	words string
}

// botWordsPage is how many of a chat's newest history items are looked through for the bot's last words.
const botWordsPage = 40

// botTextMax bounds the words the roster carries of a bot's reply or question, in characters.
const botTextMax = 400

// Read is the roster. sessions are the Orca chats this computer lists, Orca session → Persona session (nil: none). kept
// is what the bridge keeps of the bots' questions: one whose answer the bot has waits on the owner no more, though Orca
// lists it until the bot has recorded the answer on its item. Orca not running is no bots, not a failure, and so is one
// that has no bots (an older one, or Bots switched off). A failed read of the workspaces is a failure, so what the manager
// knows of the bots stands; a bot whose own chats or items cannot be read is listed without them.
func (r *BotRoster) Read(ctx context.Context, c *orcart.Client, sessions map[string]string, kept []orcawire.BotQuestion) (*proto.OrcaBotRoster, error) {
	bots, err := c.Bots(ctx)
	switch {
	case errors.Is(err, orcart.ErrNotRunning):
		return &proto.OrcaBotRoster{Running: false, Bots: []proto.OrcaBot{}}, nil
	case orcaNoMethod(err):
		return &proto.OrcaBotRoster{Running: true, Bots: []proto.OrcaBot{}}, nil
	case err != nil:
		return nil, agentBotRosterError(err)
	}
	list, homes, counted, err := c.BotsAtOnce(ctx)
	if err != nil && !orcaNoMethod(err) {
		return nil, agentBotRosterError(err)
	}
	trees, _, _, err := c.Worktrees(ctx, "")
	if err != nil {
		return nil, agentBotRosterError(err)
	}
	chats := botChatsOf(orcaOpenChats(trees, nil))
	for i := range bots {
		b := &bots[i]
		at := slices.IndexFunc(list, func(l proto.OrcaBot) bool { return l.BotID == b.BotID })
		if at >= 0 {
			b.HomeSessionID, b.NeedsYou, b.LastActiveMs = list[at].HomeSessionID, list[at].NeedsYou, list[at].LastActiveMs
		} else if home, title, active, err := c.BotHome(ctx, b.BotID); err == nil {
			b.HomeSessionID, b.HomeTitle, b.LastActiveMs = home, title, active
		}
		changed := chats.describe(b, homes[b.BotID], sessions)
		if home, ok := chats.bySession[string(b.HomeSessionID)]; ok && agents.SilentReply(b.LastSaid) {
			b.LastSaid = r.lastWords(ctx, c, b.BotID, home)
		}
		r.countItems(ctx, c, b, kept, at >= 0 && counted, changed)
	}
	r.forget(bots)
	slices.SortStableFunc(bots, func(a, b proto.OrcaBot) int { return strings.Compare(a.Name, b.Name) })
	return &proto.OrcaBotRoster{Running: true, Bots: bots}, nil
}

// countItems fills in how many of b's items wait on the owner (unless counted: Orca said so for all bots) and are open,
// and the newest question that waits. kept is Read's, and changed the newest change among the bot's chats.
func (r *BotRoster) countItems(ctx context.Context, c *orcart.Client, b *proto.OrcaBot, kept []orcawire.BotQuestion, counted bool, changed int64) {
	r.mu.Lock()
	last, known := r.items[b.BotID]
	r.mu.Unlock()
	if counted && b.NeedsYou == 0 && known && last.waiting == 0 && last.home == b.HomeSessionID && last.changed == changed && time.Since(last.at) < botItemsKeep {
		b.Open = last.open
		return
	}
	answered := map[string]bool{} // the bot's questions that Orca may still list and count, and that wait no more
	for _, q := range kept {
		if q.Reached && q.Bot == string(b.BotID) {
			answered[q.Key] = true
		}
	}
	items, err := c.BotItems(ctx, b.BotID)
	if err != nil {
		b.Open = max(last.open, b.NeedsYou)
		b.NeedsYou = max(0, b.NeedsYou-len(answered))
		return
	}
	now := time.Now()
	waiting, settled, ask := waitingItems(items.Items, answered, now)
	if !counted {
		b.NeedsYou = waiting + settled
	}
	read := botItemsRead{at: now, waiting: b.NeedsYou, open: items.Open, home: b.HomeSessionID, changed: changed}
	b.NeedsYou, b.Open = max(0, b.NeedsYou-settled), items.Open
	if b.NeedsYou > 0 {
		b.Ask = textfmt.Cut(ask, botTextMax)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.items == nil {
		r.items = map[proto.OrcaRef]botItemsRead{}
	}
	r.items[b.BotID] = read
}

// lastWords are bot's newest words when the row of home, its Home Chat, has none: a reply that only says there is
// nothing to say leaves the ones before it standing. They come from the chat's history; when that cannot be read, or its
// newest page holds none, they are the ones last found in the same chat.
func (r *BotRoster) lastWords(ctx context.Context, c *orcart.Client, bot proto.OrcaRef, home *orcaChat) string {
	r.mu.Lock()
	last := r.words[bot]
	r.mu.Unlock()
	if last.chat != home.orca {
		last = botWordsRead{chat: home.orca}
	} else if last.rev == home.rev {
		return last.words
	}
	page, err := c.History(ctx, home.orca, "", botWordsPage)
	if err != nil {
		return last.words
	}
	last.rev = home.rev
	newest := int64(0)
	for _, item := range page.Items { // whichever order the page came in
		if item.Body.Kind != "message" || item.Body.Role != "assistant" || item.Sequence < newest {
			continue
		}
		var said []string
		for _, block := range item.Body.Blocks {
			if block.Type == "text" {
				said = append(said, block.Text)
			}
		}
		if words := strings.Join(said, "\n"); !agents.SilentReply(words) {
			last.words, newest = textfmt.Cut(words, botTextMax), item.Sequence
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.words == nil {
		r.words = map[proto.OrcaRef]botWordsRead{}
	}
	r.words[bot] = last
	return last.words
}

// forget drops what is remembered of bots Orca no longer has.
func (r *BotRoster) forget(bots []proto.OrcaBot) {
	gone := func(id proto.OrcaRef) bool {
		return !slices.ContainsFunc(bots, func(b proto.OrcaBot) bool { return b.BotID == id })
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	maps.DeleteFunc(r.items, func(id proto.OrcaRef, _ botItemsRead) bool { return gone(id) })
	maps.DeleteFunc(r.words, func(id proto.OrcaRef, _ botWordsRead) bool { return gone(id) })
}

// waitingItems is how many of items wait on the owner now, and the newest question among them: what it asks to decide,
// else its gist or its words. settled are those Orca counts too, whose question is among answered. Items come newest
// activity first; one put off until later does not wait yet.
func waitingItems(items []proto.OrcaBotItem, answered map[string]bool, now time.Time) (n, settled int, ask string) {
	for _, it := range items {
		if it.Status != proto.OrcaItemNeedsYou || it.SnoozedUntilMs > now.UnixMilli() {
			continue
		}
		if it.Question != nil && answered[orcaItemKey(it)] {
			settled++
			continue
		}
		n++
		if q := it.Question; q != nil && ask == "" {
			if len(q.Decisions) > 0 {
				ask = q.Decisions[0].Question
			}
			ask = firstOf(strings.TrimSpace(ask), strings.TrimSpace(q.Gist), strings.TrimSpace(q.Text))
		}
	}
	return n, settled, ask
}

// botChats are Orca's chats on this computer, by their Orca session and by the workspace they run in. The bridge looks
// at them at every refresh: they are pointed to, not copied.
type botChats struct {
	bySession map[string]*orcaChat
	bySpace   map[string][]*orcaChat
}

func botChatsOf(chats []orcaChat) botChats {
	out := botChats{bySession: make(map[string]*orcaChat, len(chats)), bySpace: map[string][]*orcaChat{}}
	for i := range chats {
		c := &chats[i]
		out.bySession[c.orca] = c
		out.bySpace[c.tree.WorktreeID] = append(out.bySpace[c.tree.WorktreeID], c)
	}
	return out
}

// describe fills in what the chats say of b, whose Home Chat it names: from the Home Chat its folder, agent, last words
// and last turn, and what any chat in the bot's home folder is doing, since the runs it starts by itself are its work
// too. space is that folder's workspace, "" for the one the Home Chat is in. It answers the newest change among them.
func (chats botChats) describe(b *proto.OrcaBot, space string, sessions map[string]string) (changed int64) {
	b.SessionID = wireids.SessionID(sessions[string(b.HomeSessionID)])
	if home, ok := chats.bySession[string(b.HomeSessionID)]; ok && b.HomeSessionID != "" {
		space = home.tree.WorktreeID
		b.Folder, b.Agent = home.tree.Path, home.agent
		b.LastSaid = textfmt.Cut(home.row.LastAssistantMessage, botTextMax)
		// When the state it is in began: its last turn's end, or its start while it works. The row's own time moves with
		// Orca's notes in the chat too.
		b.LastActiveMs = max(b.LastActiveMs, cmp.Or(home.row.StateStartedAt, home.rev))
	}
	b.AgentLabel = agentLabel(b.Agent)
	for _, c := range chats.bySpace[space] {
		changed = max(changed, c.rev)
		switch state := botStateOfStatus(orcaChatStatus(*c.row)); state {
		case proto.OrcaBotStateBlocked:
			b.State = proto.OrcaBotStateBlocked
		case proto.OrcaBotStateWorking:
			if b.State != proto.OrcaBotStateBlocked {
				b.State = proto.OrcaBotStateWorking
			}
		case proto.OrcaBotStateIdle:
			if b.State == proto.OrcaBotStateUnknown {
				b.State = proto.OrcaBotStateIdle
			}
		}
	}
	return changed
}

// botStateOfStatus converts a chat's session status (proto.Status*) to what OrcaBot.State carries for that chat:
// blocked and working carry over; idle, done, offline and interrupted mean the chat is at rest; unknown, empty or
// unrecognized statuses read as nothing known.
func botStateOfStatus(status string) proto.OrcaBotState {
	switch status {
	case proto.StatusBlocked:
		return proto.OrcaBotStateBlocked
	case proto.StatusWorking:
		return proto.OrcaBotStateWorking
	case proto.StatusIdle, proto.StatusDone, proto.StatusOffline, proto.StatusInterrupted:
		return proto.OrcaBotStateIdle
	default:
		return proto.OrcaBotStateUnknown
	}
}

// botsTold is what the bots looked like when the manager was last told to read them: what their chats said, by Home Chat
// (tellBots), and what their own list said (tellItems).
type botsTold struct {
	mu    sync.Mutex
	chats map[string]proto.OrcaBot
	list  string
}

// tellBots has the manager read the bots again when what their chats say of them is not what it was at the last call: a
// bot's Home Chat, what its chats are doing and, once they rest, its last words. While a bot works its words change with
// every line; the manager sees them at its next look or when the bot is done. A bot that has just come to rest may have
// left its owner a question, so the bots' items are read right away and not at the next orcaBotsPoll.
func (b *Bridge) tellBots(chats []orcaChat, orcaOf map[string]string) {
	meta := b.bots.botMeta()
	if meta == nil {
		return
	}
	sessions := make(map[string]string, len(meta.homes))
	for persona, orca := range orcaOf {
		if meta.homes[orca] {
			sessions[orca] = persona
		}
	}
	all := botChatsOf(chats)
	now := make(map[string]proto.OrcaBot, len(meta.homes))
	for home := range meta.homes {
		bot := proto.OrcaBot{HomeSessionID: proto.OrcaRef(home)}
		all.describe(&bot, "", sessions)
		if bot.State == proto.OrcaBotStateWorking {
			bot.LastSaid = ""
		}
		now[home] = bot
	}
	b.told.mu.Lock()
	before := b.told.chats
	b.told.chats = now
	b.told.mu.Unlock()
	for home, bot := range now {
		if before[home].State == proto.OrcaBotStateWorking && bot.State != proto.OrcaBotStateWorking {
			b.bots.mu.Lock()
			b.bots.at = time.Time{}
			b.bots.mu.Unlock()
		}
	}
	if !maps.Equal(before, now) {
		b.local.BotsChanged()
	}
}

// tellItems does the same for what only the bots' own list says: the bots there are, their names, what they are for,
// whether they are paused, and which questions wait on the owner (waiting: their keys).
func (b *Bridge) tellItems(bots []proto.OrcaBot, waiting map[string]bool) {
	var said strings.Builder
	for _, bot := range bots {
		fmt.Fprintf(&said, "%q %q %q %q %v\n", bot.BotID, bot.Name, bot.Agent, bot.Specialty, bot.Paused)
	}
	for _, key := range slices.Sorted(maps.Keys(waiting)) {
		fmt.Fprintf(&said, "%q\n", key)
	}
	b.told.mu.Lock()
	changed := b.told.list != said.String()
	b.told.list = said.String()
	b.told.mu.Unlock()
	if changed {
		b.local.BotsChanged()
	}
}
