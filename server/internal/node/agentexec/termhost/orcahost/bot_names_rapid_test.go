package orcahost

import (
	"fmt"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
)

// Whatever chats, tabs and bots Orca lists, in whatever order, and whatever the bots' list has not caught up with yet:
//
//  1. a workspace has at most one Home Chat, and only a bot's chat is one;
//  2. a name somebody gave a chat is its title, whatever else it is;
//  3. of a bot's other chats, none goes by the bot's name, once Orca's mark or the bots' list says that it is a bot's;
//  4. a bot's Home Chat that nobody named goes by the bot's name;
//  5. the Home Chat is the one the bots' list names, as long as the list knows every chat of the workspace;
//  6. every chat has a title, and the order Orca lists them in changes none.
func TestRapidNamesOfABotsChats(t *testing.T) {
	const helper, checker = "Помощник", "Ελεγκτής"
	type space struct {
		tree orcart.Worktree
		bot  string // "" for a workspace that is no bot's
	}
	// How Orca marks a bot's home folder: not at all (an older one), with the bot's name, or without it.
	const unmarked, marked, nameless = 0, 1, 2
	folder := func(id, path, name, bot string, mark int) space {
		w := orcart.Worktree{WorktreeID: id, Path: path, WorkspaceKind: "folder", DisplayName: name, HostID: "local", BotHome: mark != unmarked}
		if mark == marked {
			w.Bot = bot
		}
		return space{w, bot}
	}
	rapid.Check(t, func(t *rapid.T) {
		mark := rapid.IntRange(unmarked, nameless).Draw(t, "mark")
		spaces := []space{folder("folder:h", "/w/bot", helper, helper, mark), folder("folder:c", "/w/bot-2", checker, checker, mark),
			folder("folder:n", "/w/notes", "Notes", "", unmarked),
			{tree: orcart.Worktree{WorktreeID: "repo::/w/app", Path: "/w/app", WorkspaceKind: "git", Branch: "refs/heads/main", HostID: "local"}}}
		var meta *botChatMeta
		if rapid.IntRange(0, 4).Draw(t, "read") > 0 {
			meta = &botChatMeta{names: map[string]string{}, titles: map[string]string{}, botIDs: map[string]proto.OrcaRef{}, homes: map[string]bool{}}
		}
		var chats []orcaChat
		tabs, given := map[string]string{}, map[string]string{}
		spaceOf, unknown := map[string]space{}, map[string]int{} // by chat; the chats of a workspace the bots' list does not know
		for _, s := range spaces {
			home := rapid.IntRange(-1, 3).Draw(t, "home in "+s.tree.WorktreeID) // which of its chats the bots' list calls the Home Chat
			for i := range rapid.IntRange(0, 4).Draw(t, "chats in "+s.tree.WorktreeID) {
				id := fmt.Sprintf("chat-%s-%d", s.tree.WorktreeID, i)
				title := rapid.SampledFrom([]string{"", "Home", "Fix login bug", "Plan the week"}).Draw(t, id+" title")
				row := &orcart.AgentRow{ConversationName: title}
				if s.bot != "" {
					row.ConversationName = s.bot // Orca names the rows of all its chats after the bot
				}
				chats = append(chats, orcaChat{orca: id, agent: rapid.SampledFrom([]string{"claude", "codex"}).Draw(t, id+" agent"), tree: s.tree, row: row})
				tabs[id], spaceOf[id] = title, s
				given[id] = rapid.SampledFrom([]string{"", "", "", "Home", "My notes", s.bot}).Draw(t, id+" given")
				if s.bot == "" {
					continue
				}
				if meta == nil || rapid.IntRange(0, 3).Draw(t, id+" new") == 0 {
					unknown[s.tree.WorktreeID]++
					continue
				}
				meta.names[id], meta.titles[id] = s.bot, title
				if i == home {
					meta.homes[id] = true
				}
			}
		}
		named := func(chats []orcaChat) (map[string]chatName, map[string]string) {
			names, titles := chatNames(chats, tabs, given, meta), map[string]string{}
			for _, c := range chats {
				entry, n := bookEntry(c.orca, c.agent, "", c.tree, 0), names[c.orca]
				entry.Title, entry.Named, entry.Bot, entry.Home = n.title, n.named, n.bot, n.home
				titles[c.orca] = ChatTitle(entry)
			}
			return names, titles
		}
		names, titles := named(chats)
		homes, untitled := map[string]string{}, map[string]int{}
		for _, c := range chats {
			id, bot, n := c.orca, spaceOf[c.orca].bot, names[c.orca]
			where := c.tree.WorktreeID
			_, listed := meta.botNameFor(id)
			if n.home {
				if bot == "" || homes[where] != "" {
					t.Fatalf("%s: a second Home Chat beside %q, or one of no bot (%q)", id, homes[where], bot)
				}
				homes[where] = id
			}
			switch title := titles[id]; {
			case title == "":
				t.Fatalf("%s has no title", id)
			case given[id] != "" && title != given[id]:
				t.Fatalf("%s is called %q, somebody named it %q", id, title, given[id])
			case given[id] == "" && bot != "" && (mark == marked || listed) && !n.home && strings.EqualFold(title, bot):
				t.Fatalf("%s is not the Home Chat and is called %q", id, title)
			case given[id] == "" && n.home && (tabs[id] == "" || tabs[id] == homeTitle) && title != bot:
				t.Fatalf("the Home Chat %s is called %q, its bot %q", id, title, bot)
			}
			if tabs[id] == homeTitle || given[id] == homeTitle {
				untitled[where]++
			}
		}
		for _, c := range chats {
			if meta.isHome(c.orca) && unknown[c.tree.WorktreeID] == 0 && homes[c.tree.WorktreeID] != c.orca {
				t.Fatalf("the bots' list names %s, the Home Chat is %q", c.orca, homes[c.tree.WorktreeID])
			}
		}
		// Two chats at once that the list does not know and that are both called Home: Orca has one open, so which of them
		// it is does not matter.
		for where, n := range unknown {
			if n > 1 && untitled[where] > 1 {
				return
			}
		}
		_, again := named(rapid.Permutation(chats).Draw(t, "order"))
		for id, title := range titles {
			if again[id] != title {
				t.Fatalf("%s is called %q, and %q in another order", id, title, again[id])
			}
		}
	})
}
