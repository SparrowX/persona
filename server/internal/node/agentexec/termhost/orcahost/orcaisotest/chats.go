package orcaisotest

import (
	"maps"
	"slices"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
)

const (
	ChatID   = "claude_0b0e9c8e_6f1a_4c3e_9d2b_4a5f6e7d8c9b"
	ChatUUID = "0b0e9c8e-6f1a-4c69-8d7e-0a1b2c3d4e5f"
	// A Codex chat: Orca's session id and its Codex thread.
	CodexID     = "codex_1234abcd"
	CodexThread = "0199c5a2-1b2c-7d3e-8f40-5a6b7c8d9e0f"
)

// Chats is a fake Orca with one Claude chat and one Codex chat (and a terminal's agent, which the bridge leaves
// alone), their history, options and pending requests as the test sets them, and the chat tabs.
type Chats struct {
	Fake           *orcarttest.Fake
	listing, mu    sync.Mutex
	state          string
	Main           string // the main agent's own state when it differs from the row's ("": the row's)
	requests       string // the pending requests' JSON
	Claude         bool   // the Claude chat is listed in worktree.ps (it has had a turn)
	codex          bool   // so is the Codex chat
	Title, Preview string
	Provider       string                       // the Claude chat's Claude session ("" before its first message)
	Tabs           []any                        // chat tabs beyond the listed chats' (session.tabs.listAll)
	Journal        []any                        // the Codex chat's journal rows, raw: every page has them all
	work           *orcarttest.Journal          // the Codex chat's journal as Orca writes one (CodexWorks); Journal then is not used
	queues         map[string]*orcarttest.Queue // the chats whose messages Queue follows, by session
	PersonOnly     bool                         // answers to requests and permission modes are taken only in Orca's own apps (1.4.321 and later)
}

// fakeCursor is the history page's liveCursor.
type fakeCursor struct {
	Epoch    string `json:"epoch"`
	Sequence int64  `json:"sequence"`
}

// fakeHistoryPage is agentSession.history's page. Items stays []any because tests inject raw journal rows.
type fakeHistoryPage struct {
	Fence      int         `json:"fence"`
	Working    bool        `json:"working"`
	Epoch      string      `json:"epoch"`
	Items      []any       `json:"items"`
	LiveCursor *fakeCursor `json:"liveCursor"`
}

// fakeProviderSession is the providerSession object history answers.
type fakeProviderSession struct {
	Key string `json:"key"`
	ID  string `json:"id"`
}

// fakeHistoryReply is agentSession.history's result envelope.
type fakeHistoryReply struct {
	OK              bool                 `json:"ok"`
	Page            any                  `json:"page"` // a fakeHistoryPage, or what a followed chat's Queue says
	ProviderSession *fakeProviderSession `json:"providerSession,omitempty"`
}

// fakeMarker is currentRequests' marker.
type fakeMarker struct {
	Version string `json:"version"`
}

// fakeRequestsReply is agentSession.currentRequests' result.
type fakeRequestsReply struct {
	Marker     fakeMarker `json:"marker"`
	JSON       string     `json:"json"`
	NextCursor any        `json:"nextCursor"`
	Restart    bool       `json:"restart,omitempty"`
}

// fakeOptionsCurrent is the default agentSession.options current value.
type fakeOptionsCurrent struct {
	PermissionMode string `json:"permissionMode"`
	Effort         string `json:"effort"`
	Model          string `json:"model"`
}

// fakeOptionsReply is agentSession.options' default result.
type fakeOptionsReply struct {
	Current fakeOptionsCurrent `json:"current"`
}

// fakeTabsSnapshot is one session.tabs.listAll snapshot.
type fakeTabsSnapshot struct {
	Worktree string `json:"worktree"`
	Tabs     []any  `json:"tabs"`
}

// fakeTabsReply is session.tabs.listAll's result.
type fakeTabsReply struct {
	Snapshots []fakeTabsSnapshot `json:"snapshots"`
}

// fakeOKValue is the {"ok":true,"value":{}} answer the write methods return.
type fakeOKValue struct {
	OK    bool     `json:"ok"`
	Value struct{} `json:"value"`
}

// fakeRevealReply is agentSession.reveal's result.
type fakeRevealReply struct {
	OK          bool   `json:"ok"`
	SessionID   string `json:"sessionId"`
	WorkspaceID string `json:"workspaceId"`
	Agent       string `json:"agent"`
	Readable    bool   `json:"readable"`
}

func NewChats(t *testing.T) *Chats {
	t.Helper()
	o := &Chats{Fake: orcarttest.New(t), state: "done", Title: "Refactor the parser", Preview: "Done: tests pass.", requests: "[]", Claude: true, codex: true, Provider: ChatUUID}
	o.trees()
	o.Fake.Handle("agentSession.history", func(p orcarttest.Params) any {
		o.mu.Lock()
		defer o.mu.Unlock()
		if id, _ := p["sessionId"].(string); o.queues[id] != nil {
			provider := &fakeProviderSession{Key: "session_id", ID: CodexThread}
			if id == ChatID {
				provider.ID = o.Provider
			}
			return fakeHistoryReply{OK: true, Page: o.queues[id].Page(orcarttest.Params{"fence": 3, "epoch": "ep-1"}), ProviderSession: provider}
		}
		page := fakeHistoryPage{Fence: 3, Working: false, Epoch: "ep-1", Items: []any{},
			LiveCursor: &fakeCursor{Epoch: "ep-1", Sequence: 0}}
		switch p["sessionId"] {
		case ChatID:
			if o.Provider == "" {
				return fakeHistoryReply{OK: true, Page: page}
			}
			return fakeHistoryReply{OK: true, Page: page, ProviderSession: &fakeProviderSession{Key: "session_id", ID: o.Provider}}
		case CodexID:
			if o.work != nil {
				reply := o.work.History(p)
				reply["providerSession"] = &fakeProviderSession{Key: "session_id", ID: CodexThread}
				return reply
			}
			page.Items = o.Journal
			page.LiveCursor = &fakeCursor{Epoch: "ep-1", Sequence: int64(len(o.Journal) * 2)}
			return fakeHistoryReply{OK: true, Page: page, ProviderSession: &fakeProviderSession{Key: "session_id", ID: CodexThread}}
		}
		return orcarttest.Fail{Code: "agent_session_identity_required"}
	})
	o.Fake.Handle("agentSession.options", func(orcarttest.Params) any {
		return fakeOptionsReply{Current: fakeOptionsCurrent{PermissionMode: "accept-edits", Effort: "high", Model: "opus"}}
	})
	o.Fake.Handle("agentSession.currentRequests", func(p orcarttest.Params) any {
		o.mu.Lock()
		defer o.mu.Unlock()
		marker := fakeMarker{Version: "v1"}
		if p["version"] != "v1" {
			return fakeRequestsReply{Marker: marker, JSON: "", NextCursor: 0, Restart: true}
		}
		return fakeRequestsReply{Marker: marker, JSON: o.requests, NextCursor: nil}
	})
	o.Fake.Handle("session.tabs.listAll", func(orcarttest.Params) any {
		o.mu.Lock()
		defer o.mu.Unlock()
		return fakeTabsReply{Snapshots: []fakeTabsSnapshot{{Worktree: "repo::/w/app", Tabs: o.Tabs}}}
	})
	for m, person := range map[string]string{"agentSession.send": "", "agentSession.cancel": "",
		"agentSession.setOption":         "change agent session permission mode",
		"agentSession.respondToApproval": "answer agent session prompts", "agentSession.respondToQuestion": "answer agent session prompts"} {
		o.Fake.Handle(m, func(p orcarttest.Params) any {
			o.mu.Lock()
			defer o.mu.Unlock()
			if o.PersonOnly && person != "" && (m != "agentSession.setOption" || p["key"] == "permissionMode") {
				return orcarttest.Refuse("invalid_argument", "Only a person using Orca desktop or mobile can "+person+".")
			}
			return fakeOKValue{OK: true}
		})
	}
	o.Fake.Handle("agentSession.reveal", func(p orcarttest.Params) any {
		return fakeRevealReply{OK: true, SessionID: p["sessionId"].(string), WorkspaceID: "repo::/w/app", Agent: "claude", Readable: true}
	})
	return o
}

// Answered are the calls of method about the fake's chats, without the one that asks who may answer (orcart.TakesAnswers).
func (o *Chats) Answered(method string) []orcarttest.Params {
	return slices.DeleteFunc(o.Fake.Params(method), func(p orcarttest.Params) bool {
		envelope, _ := p["envelope"].(orcarttest.Params)
		return envelope["sessionId"] == orcart.NoSession
	})
}

// QueueCaps are the status.get capabilities of an Orca that lets a caller change and send a chat's waiting messages, and
// tells which finished turns were read.
var QueueCaps = append([]string{orcart.CapChatQueue, orcart.CapChatQueueOrder, orcart.CapActivityMarks}, ControlsCaps...)

// ReadInOrca says whether the person reads each finished turn in Orca's own window as it comes in.
func (o *Chats) ReadInOrca(reads bool) {
	o.Fake.Handle("agentActivity.marks", func(orcarttest.Params) any {
		read := orcarttest.Params{}
		if reads {
			read["structured-agent-session-"+ChatID+":aa"], read["structured-agent-session-"+CodexID+":bb"] = 1893456000000, 1893456000000
		}
		return orcarttest.Params{"epoch": "test", "revision": 1, "reset": true, "marks": orcarttest.Params{
			"acknowledgedAgentsByPaneKey": read, "manuallyUnreadTurnsByPaneKey": orcarttest.Params{}}}
	})
}

// Queue has the fake follow the messages of the chat session (ChatID or CodexID): what a turn makes wait, and what goes
// in when, as Orca does (orcarttest.Queue). Its row works while a turn runs, and its options report steering.
func (o *Chats) Queue(session, steering string) *orcarttest.Queue {
	q := orcarttest.NewQueue(steering, o.trees)
	o.mu.Lock()
	if o.queues == nil {
		o.queues = map[string]*orcarttest.Queue{}
		o.Fake.SetStatus(orcarttest.Params{"capabilities": QueueCaps})
	}
	o.queues[session] = q
	queues := maps.Clone(o.queues)
	o.mu.Unlock()
	o.Fake.AnswerQueues(queues)
	o.Fake.Handle("agentSession.options", func(p orcarttest.Params) any {
		options := orcarttest.Params{"current": orcarttest.Params{"permissionMode": "accept-edits", "effort": "high", "model": "opus"}}
		o.mu.Lock()
		followed := o.queues[p["sessionId"].(string)]
		o.mu.Unlock()
		if followed != nil {
			return followed.Options(options)
		}
		return options
	})
	o.trees()
	return q
}

// CodexWorks gives the Codex chat an exchange as Orca writes it, tool calls and file changes in rows of their own: a
// command, an edit, a command that failed, and one that printed output; and how full its context is.
func (o *Chats) CodexWorks(output string) {
	j := orcarttest.NewJournal("ep-1")
	words := func(role, text string) orcarttest.Params {
		return orcarttest.Params{"kind": "message", "role": role, "blocks": []any{orcarttest.Params{"type": "text", "text": text}}}
	}
	command := func(id, line, output string, code int) {
		j.Write("item-"+id, orcarttest.Params{"kind": "tool-call", "callId": id, "name": "shell", "input": orcarttest.Params{"command": "/bin/bash -lc '" + line + "'", "cwd": "/w/app"},
			"state": "completed", "exitCode": code, "durationMs": 1200, "output": output})
	}
	j.Write("u-1", words("user", "Move the port to 8080"))
	command("c-1", "grep -rn 80 .", "main.go:3:const Port = 80", 0)
	j.Write("item-d-1", orcarttest.Params{"kind": "diff", "path": "/w/app/main.go", "patch": "@@ -3 +3 @@\n-const Port = 80\n+const Port = 8080\n"})
	command("c-2", "go vet ./...", "no such flag", 1)
	command("c-3", "go test ./...", output, 0)
	j.Write("a-1", words("assistant", "The port is 8080 now."))
	o.mu.Lock()
	o.work = j
	o.mu.Unlock()
	o.Fake.SetJournal(CodexID, j)
	o.Fake.Handle("agentSession.options", func(orcarttest.Params) any {
		return orcarttest.Params{"current": orcarttest.Params{"model": "gpt-6.2-sol"}, "contextUsage": orcarttest.Params{"current": orcarttest.Params{
			"used": orcarttest.Params{"kind": "report", "usedTokens": 52000, "windowTokens": 258400}}}}
	})
}

func (o *Chats) trees() {
	o.listing.Lock() // what is listed last is the chats as they are
	defer o.listing.Unlock()
	o.mu.Lock()
	state, main, claude, codex, preview, title := o.state, o.Main, o.Claude, o.codex, o.Preview, o.Title
	codexState, codexAt, claudeAt := "done", 1793850001000, 1793850000000
	for session, q := range o.queues {
		now := "done"
		if q.RowWorks() {
			now = "working"
		}
		if session == CodexID {
			codexState, codexAt = now, codexAt+q.RowAt()*1000
		} else {
			state, claudeAt = now, claudeAt+q.RowAt()*1000
		}
	}
	o.mu.Unlock()
	if main == "" {
		main = state
	}
	agents := []any{}
	if claude {
		agents = append(agents, orcarttest.Params{"paneKey": "structured-agent-session-" + ChatID + ":aa", "agentType": "claude",
			"state": state, "mainAgent": orcarttest.Params{"state": main}, "conversationName": title,
			"lastAssistantMessage": preview, "updatedAt": claudeAt, "stateStartedAt": claudeAt})
	}
	if codex {
		agents = append(agents, orcarttest.Params{"paneKey": "structured-agent-session-" + CodexID + ":bb", "agentType": "codex",
			"state": codexState, "conversationName": "Fix the build", "updatedAt": codexAt, "stateStartedAt": codexAt})
	}
	agents = append(agents, orcarttest.Params{"paneKey": "tab-1:leaf-1", "agentType": "claude", "state": "done"})
	o.Fake.SetWorktrees(orcarttest.Params{"worktreeId": "repo::/w/app", "path": "/w/app", "branch": "refs/heads/feat",
		"hostId": "local", "parentWorktreeId": "repo::/w/main", "agents": agents})
}

func (o *Chats) Set(state, requests string) {
	o.mu.Lock()
	o.state, o.requests = state, requests
	o.mu.Unlock()
	o.trees()
}

// With changes the fake's chats under its lock, then lists them again.
func (o *Chats) With(change func(o *Chats)) {
	o.mu.Lock()
	change(o)
	o.mu.Unlock()
	o.trees()
}

// ControlsCaps are the status.get capabilities of an Orca whose chats take every control (1.4.277); FilesCaps of one
// whose rewinds can put the files back too (1.4.292).
var (
	ControlsCaps = []string{"terminal.prompt-delivery.v1", orcart.CapChatRename, orcart.CapChatRewind, orcart.CapAttentionAck}
	FilesCaps    = append([]string{orcart.CapChatRewindFiles}, ControlsCaps...)
)

// fakeControlsModels is one model in the options reply.
type fakeControlsModel struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Efforts []any  `json:"efforts"`
}

// fakeControlsOptionsReply is the options answer Controls installs, with rewind and models.
type fakeControlsOptionsReply struct {
	Current orcarttest.Params   `json:"current"`
	Rewind  fakeRewindSupported `json:"rewind"`
	Models  []fakeControlsModel `json:"models"`
}

// fakeRewindSupported is the options rewind object.
type fakeRewindSupported struct {
	Supported bool `json:"supported"`
}

func (o *Chats) Controls(current orcarttest.Params) {
	o.Fake.SetStatus(orcarttest.Params{"capabilities": ControlsCaps})
	o.Fake.Handle("agentSession.options", func(orcarttest.Params) any {
		o.mu.Lock()
		defer o.mu.Unlock()
		cur := orcarttest.Params{}
		for k, v := range current {
			cur[k] = v
		}
		return fakeControlsOptionsReply{Current: cur, Rewind: fakeRewindSupported{Supported: true},
			Models: []fakeControlsModel{
				{ID: "opus", Label: "Opus", Efforts: []any{"low", "high", "max"}},
				{ID: "gpt-6.2-sol", Label: "Sol", Efforts: []any{orcarttest.Params{"value": "low"},
					orcarttest.Params{"value": "xhigh"}, orcarttest.Params{"value": "ultra"}}},
			}}
	})
	o.Fake.Handle("agentSession.setOption", func(p orcarttest.Params) any { // Orca keeps what it was set to
		o.mu.Lock()
		defer o.mu.Unlock()
		if k, _ := p["key"].(string); k != "" {
			current[k] = p["value"]
		}
		return fakeOKValue{OK: true}
	})
}
