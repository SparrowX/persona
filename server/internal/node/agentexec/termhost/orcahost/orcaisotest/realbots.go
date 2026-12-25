//go:build orcaiso

package orcaisotest

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Bot is a bot the isolated Orca has from its start. Orca lets nothing on the local socket make one ("A bot can't create
// a bot"), so it is in the store the server reads when it starts.
type Bot struct {
	ID, Name string
	Agent    string // the agent Orca runs its chats with, a stand-in's name (ChatAgent)
	Folder   string // its home folder's name, as Orca makes it: "bot" and "bot-2" for names without Latin letters
	Paused   bool
}

// The records of Orca's store that a bot is: itself, its home folder's workspace, and the group those are in. Their
// fields are what Orca 1.4.322 needs to take the record for one of its own.
type (
	storedBot struct {
		ID                string           `json:"id"`
		Name              string           `json:"name"`
		HostID            string           `json:"hostId"`
		Folder            string           `json:"folder"`
		FolderWorkspaceID string           `json:"folderWorkspaceId"`
		Agent             string           `json:"agent"`
		Avatar            *string          `json:"avatar"`
		Paused            bool             `json:"paused"`
		Notifications     storedBotNotices `json:"notifications"`
		Members           []string         `json:"members"`
		Slack             *string          `json:"slack"`
		CreatedAt         int64            `json:"createdAt"`
		UpdatedAt         int64            `json:"updatedAt"`
	}
	storedBotNotices struct {
		NeedsPermission bool `json:"needsPermission"`
		TaskComplete    bool `json:"taskComplete"`
		CouldNotFinish  bool `json:"couldNotFinish"`
	}
	storedGroup struct {
		ID          string  `json:"id"`
		Name        string  `json:"name"`
		ParentPath  string  `json:"parentPath"`
		CreatedFrom string  `json:"createdFrom"`
		Color       *string `json:"color"`
		TabOrder    int     `json:"tabOrder"`
		IsCollapsed bool    `json:"isCollapsed"`
		CreatedAt   int64   `json:"createdAt"`
		UpdatedAt   int64   `json:"updatedAt"`
	}
	storedFolder struct {
		ID             string `json:"id"`
		ProjectGroupID string `json:"projectGroupId"`
		Name           string `json:"name"`
		FolderPath     string `json:"folderPath"`
		Comment        string `json:"comment"`
		IsArchived     bool   `json:"isArchived"`
		IsUnread       bool   `json:"isUnread"`
		IsPinned       bool   `json:"isPinned"`
		SortOrder      int64  `json:"sortOrder"`
		LastActivityAt int64  `json:"lastActivityAt"`
		CreatedAt      int64  `json:"createdAt"`
		UpdatedAt      int64  `json:"updatedAt"`
	}
	storedProfile struct {
		SchemaVersion    int            `json:"schemaVersion"`
		Bots             []storedBot    `json:"bots"`
		ProjectGroups    []storedGroup  `json:"projectGroups"`
		FolderWorkspaces []storedFolder `json:"folderWorkspaces"`
	}
)

// WithBots has the server start on a profile that has bots, each with its home folder. They are written as the JSON
// store of older versions, which Orca moves into its database at its first start.
func WithBots(bots ...Bot) func(*testing.T, *Runtime) {
	return func(t *testing.T, o *Runtime) {
		t.Helper()
		const group = "cccccccc-3333-4333-8333-333333333333"
		now, folders := time.Now().UnixMilli(), filepath.Join(o.Home, ".orca", "bots")
		store := storedProfile{SchemaVersion: 1, ProjectGroups: []storedGroup{{ID: group, Name: "Bots", ParentPath: folders, CreatedFrom: "manual", CreatedAt: now, UpdatedAt: now}}}
		for _, b := range bots {
			folder := filepath.Join(folders, b.Folder)
			if err := os.MkdirAll(folder, 0o700); err != nil {
				t.Fatal(err)
			}
			space := "f" + b.ID[1:] // an id of its own, of the same form
			store.Bots = append(store.Bots, storedBot{ID: b.ID, Name: b.Name, HostID: "local", Folder: b.Folder, FolderWorkspaceID: space, Agent: b.Agent, Paused: b.Paused,
				Members: []string{}, CreatedAt: now, UpdatedAt: now})
			store.FolderWorkspaces = append(store.FolderWorkspaces, storedFolder{ID: space, ProjectGroupID: group, Name: b.Name, FolderPath: folder, SortOrder: now,
				LastActivityAt: now, CreatedAt: now, UpdatedAt: now})
		}
		b, err := json.Marshal(store)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(o.meta), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(filepath.Dir(o.meta), "orca-data.json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// OpenHome opens the bot's Home Chat, which starts its agent, and is the chat's Orca session.
func (o *Runtime) OpenHome(t *testing.T, bot string) string {
	t.Helper()
	var home struct {
		SessionID string `json:"sessionId"`
	}
	if err := o.Client.Call(Context(t), time.Minute, "bots.chat.open", struct {
		BotID string `json:"botId"`
	}{bot}, &home); err != nil || home.SessionID == "" {
		t.Fatalf("the Home Chat of %s: %q, %v", bot, home.SessionID, err)
	}
	return home.SessionID
}

// OrcaAs runs Orca's own CLI as the agent a does, from its chat: the bot adds and changes its items that way.
func (o *Runtime) OrcaAs(t *testing.T, a *ChatAgent, args ...string) {
	t.Helper()
	env, err := os.ReadFile(filepath.Join(a.dir, "env"))
	if err != nil {
		t.Fatalf("the agent has not started: %v", err)
	}
	cmd := exec.CommandContext(Context(t), filepath.Join(filepath.Dir(o.meta), "cli", "bin", "orca"), args...)
	cmd.Dir, cmd.Env = o.Home, strings.Split(string(env), "\x00")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("orca %v: %v\n%s", args, err, out)
	}
}
