package orcahost

import (
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
)

// What Orca's workspaces and chats are called in Persona (docs/integrations/orca.md "Names", #41187). Every row, pane and
// closed chat of a workspace has its name from SpaceName, and every chat its title from ChatTitle.

// homeTitle is what Orca calls each bot's Home Chat until somebody names it, in whatever language it runs (Orca 1.4.277
// to 1.4.322).
const homeTitle = "Home"

// SpaceName is what a workspace is called. A folder workspace has the name it has in Orca, which its folder's need not
// resemble (a bot's folder is "bot-2" when the bot's name has no Latin letters); a Git worktree is called by its branch.
func SpaceName(w Worktree) string {
	if name := strings.TrimSpace(w.DisplayName); name != "" && FolderWorkspace(w) {
		return name
	}
	return SpaceLabel(w.Branch, w.Path)
}

// StandsForFolder: s is the workspace of a folder called base, which a start in that folder joins: one of that name or,
// whatever it is called, a folder workspace on such a folder.
func StandsForFolder(s host.Space, base string) bool {
	if FolderKind(s.WorkspaceKind) {
		return filepath.Base(s.Cwd) == base
	}
	return s.Label == base
}

// ChatTitle is what a chat of the book is listed as. A title somebody gave it always stands. Otherwise a bot's open Home
// Chat goes by the bot's name, since Orca calls each of them "Home", and no other chat of the bot does, though Orca's
// agent rows name all of them after it (#38557): an earlier Home Chat is "Home" again, and one Orca has no title for is
// called by its agent, as on its tab in Orca.
func ChatTitle(e orcawire.BookEntry) string {
	botsOwn := e.Bot != "" && (e.Title == "" || sameChatTitle(e.Title, e.Bot))
	switch {
	case e.Title != "" && e.Title == e.Named:
		return e.Title
	case e.Home && (botsOwn || e.Title == homeTitle):
		return e.Bot
	case botsOwn:
		return orcaProviderName(e.Agent)
	}
	return firstOf(e.Title, filepath.Base(e.Cwd))
}

// bookEntry is what the book keeps of a chat Orca has in tree, but for its name.
func bookEntry(orca, agent, provider string, tree Worktree, updated int64) orcawire.BookEntry {
	return orcawire.BookEntry{Orca: orca, Agent: agent, Provider: provider, Cwd: tree.Path, Space: tree.WorktreeID,
		SpaceName: SpaceName(tree), Branch: tree.Branch, Parent: Parent(tree.WorktreeID, tree.ParentWorktreeID), Updated: updated}
}

// nameSpaces gives the closed chats' rows the names their workspaces have now, where Orca still has the workspace: the
// book has the one from when a chat was last open, or none.
func nameSpaces(rows []*orcawire.SessionRow, trees []Worktree) {
	now := make(map[orcawire.SpaceID]string, len(trees))
	for _, w := range trees {
		if localWorkspace(w) {
			now[orcawire.SpaceID(w.WorktreeID)] = SpaceName(w)
		}
	}
	for _, row := range rows {
		if name := now[row.SpaceID]; name != "" {
			row.SpaceName = name
		}
	}
}

// chatName is what Orca has for an open chat's name: its own title ("" for none), the name somebody gave its tab, the
// bot whose chat it is, and whether it is that bot's Home Chat.
type chatName struct {
	title, named, bot string
	home              bool
}

// chatNames are the open chats' names, by Orca session. A bot's workspace has one Home Chat: the one the bots' list
// (meta, read every 20 s) says, unless there is a chat the list does not know yet, under Orca's title for a Home Chat in
// a workspace Orca marks as a bot's home. That one is newer: Orca or this bridge has just started, or a reset opened it.
func chatNames(chats []orcaChat, tabTitles, customTitles map[string]string, meta *botChatMeta) map[string]chatName {
	names := make(map[string]chatName, len(chats))
	homes := map[string]string{} // workspace → its Home Chat
	for _, c := range chats {
		n := chatName{title: resolveChatTitle(c, tabTitles[c.orca], customTitles[c.orca], meta),
			named: strings.TrimSpace(customTitles[c.orca])}
		n.bot, _ = c.bot(meta)
		names[c.orca] = n
		_, known := meta.botNameFor(c.orca)
		space := c.tree.WorktreeID
		if !known && c.tree.BotHome && n.title == homeTitle || meta.isHome(c.orca) && homes[space] == "" {
			homes[space] = c.orca
		}
	}
	for _, orca := range homes {
		n := names[orca]
		n.home = n.bot != ""
		names[orca] = n
	}
	return names
}

// bot is the bot whose chat c is, by the bot's name: Orca's mark on the bot's home folder, there before the bots' list
// (meta) is read and right at once after a rename, else the list's.
func (chat orcaChat) bot(meta *botChatMeta) (string, bool) {
	if name := strings.TrimSpace(chat.tree.Bot); chat.tree.BotHome && name != "" {
		return name, true
	}
	return meta.botNameFor(chat.orca)
}
