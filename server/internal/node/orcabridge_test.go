package node

import (
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/cindy"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
)

// orcaBridgeNode is a node with a fake hub whose engine's bridge runs against the fake Orca.
func orcaBridgeNode(t *testing.T) (*Node, *runtimeHub, *orcaisotest.Chats) {
	t.Helper()
	o := orcaisotest.NewChats(t)
	n, hub := orcaBridgeNodeOn(t, o)
	waitFor(t, "the chat listed", func() bool { _, ok := listed(t, n)[orcaisotest.ChatUUID]; return ok })
	return n, hub, o
}

// orcaBridgeNodeOn is a node whose bridge runs against o, with its book in book ("": in memory).
func orcaBridgeNodeOn(t *testing.T, o *orcaisotest.Chats) (*Node, *runtimeHub) {
	t.Helper()
	saved, savedPoll, savedTabs := orcaClient, orcaBridgePoll, orcaTabsPoll
	orcaClient = func() *orcart.Client { return &orcart.Client{MetaPath: o.Fake.MetaPath} }
	orcaBridgePoll, orcaTabsPoll = 50*time.Millisecond, 50*time.Millisecond
	n, hub := runtimeNode(t)
	if n.runtimeHost == nil {
		t.Fatal("no runtime host")
	}
	n.runtimeHost.setOrcaBridge(true)
	t.Cleanup(func() {
		n.runtimeHost.setOrcaBridge(false)
		orcaClient, orcaBridgePoll, orcaTabsPoll = saved, savedPoll, savedTabs
	})
	return n, hub
}

// A Claude chat is listed under its Claude session (its transcript), in its worktree's space, with Orca's title,
// last answer and modes in Persona's words, as one of the Orca engine's (host orca); a Codex chat as its Codex thread;
// terminals are not the bridge's.
func TestOrcaBridgeListsChats(t *testing.T) {
	n, _, _ := orcaBridgeNode(t)
	s := listed(t, n)[orcaisotest.ChatUUID]
	if s.Title != "Refactor the parser" || s.Cwd != "/w/app" || s.SpaceID != "repo::/w/app" || s.SpaceName != "feat" ||
		s.SpaceKind != proto.EngineOrca || s.ParentSpaceID != "repo::/w/main" || s.Status != proto.StatusDone || s.Agent != "claude" ||
		s.Host != proto.EngineOrca {
		t.Fatalf("row %+v", s)
	}
	if s.PermissionMode != "acceptEdits" || s.Capabilities == nil || !s.Capabilities.Send || !s.Capabilities.Interrupt ||
		s.Capabilities.Terminal || s.Capabilities.Modes == nil || !*s.Capabilities.Modes {
		t.Fatalf("modes / capabilities %+v %+v", s.PermissionMode, s.Capabilities)
	}
	for id := range listed(t, n) {
		if id == orcaisotest.ChatID || id == "tab-1:leaf-1" {
			t.Errorf("listed %s", id)
		}
	}
}

// Both bridges shorten the preview before sending a runtime snapshot. Preserve line boundaries
// long enough to distinguish the delivery marker from a mention in ordinary text.
func TestBridgeReportedBotmuxPreview(t *testing.T) {
	const marker = "BOTMUX_NOTHING_TO_SEND"
	steps := []struct{ reply, want string }{
		{marker + "\nBuild passed.", "Build passed."},
		{marker + "\r\n" + marker, "Build passed."},
		{"The literal " + marker + " is documented.", "The literal " + marker + " is documented."},
	}
	t.Run("Orca", func(t *testing.T) {
		n, _, chats := orcaBridgeNode(t)
		for index, step := range steps {
			title := fmt.Sprintf("Step %d", index)
			chats.With(func(chat *orcaisotest.Chats) { chat.Preview = step.reply; chat.Title = title })
			waitFor(t, "the new chat preview", func() bool { return listed(t, n)[orcaisotest.ChatUUID].Title == title })
			if got := listed(t, n)[orcaisotest.ChatUUID].LastText; got != step.want {
				t.Fatalf("preview for %q: got %q, want %q", step.reply, got, step.want)
			}
		}
	})
	t.Run("Cindy", func(t *testing.T) {
		h := &runtimeConn{}
		for _, step := range steps {
			result, _ := cindy.MapSessionRow(cindy.DBRow{ID: "sample", ListPreview: step.reply}, false, false, nil)
			raw, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			var row proto.Session
			if err := json.Unmarshal(raw, &row); err != nil {
				t.Fatal(err)
			}
			h.sessions = normalizeRuntimeSessions(h, []proto.Session{row})
			if got := h.sessions[0].LastText; got != step.want {
				t.Fatalf("preview for %q: got %q, want %q", step.reply, got, step.want)
			}
		}
	})
}

// Before the transcript is on disk the bridge answers session.items from Orca's journal with a page the hub can read:
// history is a string (the journal's epoch; the hub's itemSpan), never a bool (#4886).
func TestOrcaBridgeItemsBeforeTranscriptDecodeAsSpan(t *testing.T) {
	n, _, _ := orcaBridgeNode(t)
	raw, err := nodeCall(t, n, "session.items", map[string]any{"session_id": orcaisotest.ChatUUID})
	if err != nil {
		t.Fatal(err)
	}
	var page struct {
		Items   []json.RawMessage `json:"items"`
		History string            `json:"history,omitempty"`
		ToSeq   *int              `json:"to_seq,omitempty"`
	}
	if err := json.Unmarshal(raw, &page); err != nil {
		t.Fatalf("hub can't read %s: %v", raw, err)
	}
	if len(page.Items) != 0 || page.History != "orca:ep-1.items2" || page.ToSeq == nil || *page.ToSeq != 0 {
		t.Fatalf("page %s", raw)
	}
}

// A Codex chat is listed once, as its Codex thread (the node lists no second row from Codex's history), named and placed
// like a Claude chat, with how full its context is, which a Claude chat's transcript says instead. Its content is Orca's
// journal: the work folds into one line that says what it did and opens into it, a long output is there whole. A message
// goes to its Orca session. While the hub has it open, what the hub does not have comes to it unasked (#41424).
func TestOrcaBridgeCodexChat(t *testing.T) {
	o, long := orcaisotest.NewChats(t), strings.Repeat("ok  package\n", 4000)
	o.CodexWorks(long)
	n, hub := orcaBridgeNodeOn(t, o)
	waitFor(t, "the chat's context", func() bool { return listed(t, n)[orcaisotest.CodexID].ContextTokens == 52000 })
	rows := listed(t, n)
	s := rows[orcaisotest.CodexID]
	if s.Agent != "codex" || s.Title != "Fix the build" || s.SpaceID != "repo::/w/app" || s.Host != proto.EngineOrca || s.SourceKind != proto.SourceRuntime ||
		s.Capabilities == nil || !s.Capabilities.Send || s.ContextWindow != 258400 || rows[orcaisotest.ChatUUID].ContextTokens != 0 {
		t.Fatalf("row %+v among %v", s, orcaListedIDs(rows))
	}
	for id, r := range rows {
		if r.SourceThreadID == orcaisotest.CodexThread || id == orcaisotest.CodexThread {
			t.Errorf("the Codex thread listed again as %s (%s)", id, r.SourceKind)
		}
	}
	call := func(method, params string, out any) {
		t.Helper()
		p := map[string]any{}
		_ = json.Unmarshal([]byte(params), &p)
		p["session_id"] = orcaisotest.CodexID
		raw, err := nodeCall(t, n, method, p)
		if err == nil {
			err = json.Unmarshal(raw, out)
		}
		if err != nil {
			t.Fatalf("%s %s: %v", method, params, err)
		}
	}
	var page struct {
		Items   []proto.Item `json:"items"`
		History string       `json:"history"`
		ToSeq   int          `json:"to_seq"`
		More    *bool        `json:"more"`
	}
	call("session.items", `{"turns":2,"fold_work":true}`, &page)
	if len(page.Items) != 3 || page.Items[1].Fold == nil || page.Items[2].Text != "The port is 8080 now." || page.History != "orca:ep-1.items2" || page.ToSeq != 6 {
		t.Fatalf("the chat %+v", page)
	}
	fold := page.Items[1].Fold
	if fold.Tools != 4 || fold.Errors != 1 || !slices.Equal(fold.ToolNames, []string{"Bash", "Edit"}) || len(fold.Changes) != 1 ||
		fold.Changes[0] != (proto.FoldChange{Path: "/w/app/main.go", Add: 1, Del: 1, Exact: true}) {
		t.Fatalf("its work %+v", fold)
	}
	call("session.items", fmt.Sprintf(`{"from_seq":%d,"through_seq":%d}`, page.Items[1].Seq, fold.ThroughSeq), &page)
	last := page.Items[len(page.Items)-1]
	if page.More == nil || *page.More || len(page.Items) != 8 || !strings.Contains(string(page.Items[0].ToolInput), `"grep -rn 80 ."`) || last.FullSize != len(long) {
		t.Fatalf("the work opened %+v", page)
	}
	var whole proto.Item
	if call("session.item", fmt.Sprintf(`{"item_id":%q}`, last.ID), &whole); whole.Text != long || whole.ID != last.ID {
		t.Fatalf("the long output has %d bytes as %s", len(whole.Text), whole.ID)
	}
	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": orcaisotest.CodexID, "text": "and the tests", "client_msg_id": "m-codex"}); err != nil {
		t.Fatal(err)
	}
	if sends := o.Fake.Params("agentSession.send"); len(sends) != 1 || sends[0]["envelope"].(map[string]any)["sessionId"] != orcaisotest.CodexID {
		t.Fatalf("sends %v", sends)
	}
	call("session.watch", `{"since_seq":2,"history":"orca:ep-1.items2"}`, &struct{}{})
	waitFor(t, "what the hub missed", func() bool { hub.mu.Lock(); defer hub.mu.Unlock(); return len(hub.items) > 0 })
	if n.runtimes.resetWatches(); (orcaBridgeLocal{runtime: n.runtimeHost}).Watched(orcaisotest.CodexID) {
		t.Fatal("the chat is open without a hub")
	}
	if bad := o.Fake.Invalid(); len(bad) > 0 {
		t.Fatalf("Orca's schema refused %v", bad)
	}
}

// orcaListedIDs are a map's keys, for a failure's message.
func orcaListedIDs[V any](m map[string]V) []string { return slices.Collect(maps.Keys(m)) }

// A chat with no turn yet is not in worktree.ps, only among Orca's chat tabs: it is listed at once, under Orca's own
// session id (it has no Claude session yet), read from its journal. Its first message makes Claude's session and
// Orca's row: the chat keeps its id, and its content is from then on the Claude transcript, which the row names (the
// node then names the Claude session among its aliases, runtimes.md "Runtimes that run Claude Code").
func TestOrcaBridgeListsANewChatBeforeItsFirstMessage(t *testing.T) {
	o := orcaisotest.NewChats(t)
	o.With(func(o *orcaisotest.Chats) {
		o.Claude, o.Provider = false, ""
		o.Tabs = []any{map[string]any{"type": "agent-session", "id": "agent-session:" + orcaisotest.ChatID, "title": "Claude Chat",
			"sessionId": orcaisotest.ChatID, "agent": "claude"}}
	})
	n, _ := orcaBridgeNodeOn(t, o)
	waitFor(t, "the new chat listed", func() bool { _, ok := listed(t, n)[orcaisotest.ChatID]; return ok })
	s := listed(t, n)[orcaisotest.ChatID]
	if s.Title != "Claude Chat" || s.Status != proto.StatusIdle || s.Agent != "claude" || s.Host != proto.EngineOrca || !s.Capabilities.Send {
		t.Fatalf("row %+v", s)
	}
	if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": orcaisotest.ChatID, "text": "hello", "client_msg_id": "m-first"}); err != nil {
		t.Fatal(err)
	}
	sdkTranscript(t, n, orcaisotest.ChatUUID, "Done: tests pass.")
	o.With(func(o *orcaisotest.Chats) { o.Claude, o.Provider = true, orcaisotest.ChatUUID })
	waitFor(t, "the row naming its transcript", func() bool {
		freshOffline()
		rows := listed(t, n)
		s, ok := rows[orcaisotest.ChatID]
		_, twice := rows[orcaisotest.ChatUUID]
		return ok && !twice && s.Title == "Refactor the parser" && slices.Contains(s.Aliases(), orcaisotest.ChatUUID)
	})
}

// A chat closed in Orca stays listed, not running, from the bridge's book, also after the node restarts: its content is
// its transcript's, and a message opens it in Orca again (agentSession.reveal) and goes to it there, never to a terminal.
// Closing it in Persona takes it off the list.
func TestOrcaBridgeKeepsClosedChatsAcrossRestarts(t *testing.T) {
	book := filepath.Join(t.TempDir(), "chats.json")
	saved := orcaBookPath
	orcaBookPath = func() string { return book }
	t.Cleanup(func() { orcaBookPath = saved })
	o := orcaisotest.NewChats(t)
	n, _ := orcaBridgeNodeOn(t, o)
	waitFor(t, "the chat listed", func() bool { _, ok := listed(t, n)[orcaisotest.ChatUUID]; return ok })
	n.runtimeHost.setOrcaBridge(false) // the book is written when the bridge stops
	o.With(func(o *orcaisotest.Chats) { o.Claude = false })

	n2, _ := orcaBridgeNodeOn(t, o) // the node again, after a restart: only the book knows the chat
	waitFor(t, "the closed chat listed", func() bool {
		s, ok := listed(t, n2)[orcaisotest.ChatUUID]
		return ok && s.Status == proto.StatusOffline
	})
	s := listed(t, n2)[orcaisotest.ChatUUID]
	if s.Title != "Refactor the parser" || s.Host != proto.EngineOrca || s.SpaceID != "repo::/w/app" || !s.Capabilities.Send {
		t.Fatalf("row %+v", s)
	}
	if _, err := nodeCall(t, n2, "session.send", map[string]any{"session_id": orcaisotest.ChatUUID, "text": "go on", "client_msg_id": "m-2"}); err != nil {
		t.Fatal(err)
	}
	reveals, sends := o.Fake.Params("agentSession.reveal"), o.Fake.Params("agentSession.send")
	if len(reveals) != 1 || reveals[0]["sessionId"] != orcaisotest.ChatID || len(sends) != 1 ||
		sends[0]["envelope"].(map[string]any)["sessionId"] != orcaisotest.ChatID {
		t.Fatalf("reveals %v sends %v", reveals, sends)
	}
	if c := o.Fake.Count("terminal.create"); c != 0 {
		t.Fatalf("%d terminals opened", c)
	}
	o.Fake.Reset()
	if _, err := nodeCall(t, n2, "session.close", map[string]any{"session_id": orcaisotest.ChatUUID}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the closed chat off the list", func() bool { _, ok := listed(t, n2)[orcaisotest.ChatUUID]; return !ok })
	if c := o.Fake.Count("agentSession.close"); c != 0 {
		t.Fatalf("closed in Orca %d times", c)
	}
}

// A page an agent shows in an Orca chat comes from Orca, for the chat behind the session: the one the bridge lists, and
// with the bridge gone the one its book has. What Orca does not have is not looked for on the disk.
func TestOrcaChatPageComesFromOrca(t *testing.T) {
	book, saved := filepath.Join(t.TempDir(), "chats.json"), orcaBookPath
	orcaBookPath = func() string { return book }
	t.Cleanup(func() { orcaBookPath = saved })
	n, _, o := orcaBridgeNode(t)
	o.Fake.SetVisual(orcaisotest.ChatID, "latency.html", "<h1>Latency</h1>")
	page := func(id string) (html string) {
		raw, err := nodeCall(t, n, "session.visualization", map[string]any{"session_id": orcaisotest.ChatUUID, "item_id": id})
		_ = json.Unmarshal(raw, &html)
		return fmt.Sprint(html[strings.LastIndex(html, "</style>")+1:], err)
	}
	t.Cleanup(freshOffline)
	writeTranscript(t, n.home, "/w/app", orcaisotest.ChatUUID, time.Now().Add(-time.Minute),
		`{"type":"user","uuid":"u1","timestamp":"2026-11-04T10:00:00Z","cwd":"/w/app","message":{"role":"user","content":"draw it"}}`,
		`{"type":"assistant","uuid":"a1","entrypoint":"orca","timestamp":"2026-11-04T10:00:05Z","message":{"role":"assistant","content":[{"type":"text","text":"::orca-visual{file=\"latency.html\"}\n::orca-visual{file=\"gone.html\"}"}]}}`)
	o.With(func(o *orcaisotest.Chats) { o.Title = "Latency" }) // the bridge names the transcript again
	waitFor(t, "the page", func() bool { freshOffline(); return strings.HasSuffix(page("a1#1"), "<h1>Latency</h1><nil>") })
	if got := page("a1#2"); !strings.Contains(got, "not_found") {
		t.Errorf("a page that is gone: %s", got)
	}
	n.runtimeHost.setOrcaBridge(false) // the book is written when the bridge stops
	if got := page("a1#1"); !strings.HasSuffix(got, "<h1>Latency</h1><nil>") {
		t.Errorf("with the bridge gone: %s", got)
	}
}

// The bridge's refusals keep the codes the node and the apps act on, and carry a reason the hub words in the user's
// language; Orca's own words go with a refusal.
func TestOrcaBridgeErrorsCarryReasons(t *testing.T) {
	n, _, o := orcaBridgeNode(t)
	o.Fake.Handle("agentSession.send", func(map[string]any) any {
		return map[string]any{"ok": false, "refusal": map[string]any{"code": "agent_session_busy", "message": "The chat is busy."}}
	})
	_, err := nodeCall(t, n, "session.send", map[string]any{"session_id": orcaisotest.ChatUUID, "text": "x", "client_msg_id": "m-r"})
	if err == nil || !strings.Contains(err.Error(), "The chat is busy.") {
		t.Fatalf("refusal %v", err)
	}
	_, err = nodeCall(t, n, "session.interrupt", map[string]any{"session_id": "5d2c7a10-3b4e-4f6a-8c9d-0e1f2a3b4c5d"})
	if err == nil {
		t.Fatal("an unknown chat interrupted")
	}
}

// A session the bridge does not list is not Orca's: asked who owns it (session.items, runtimeFor), the bridge says
// so instead of answering an empty page, and the node does not hand the session to it. An empty page claimed every
// session the node had lost track of, an assistant conversation included, and its next message was refused with
// "This chat is no longer in Orca".
func TestOrcaBridgeDoesNotClaimOtherSessions(t *testing.T) {
	n, _, _ := orcaBridgeNode(t)
	const other = "5d2c7a10-3b4e-4f6a-8c9d-0e1f2a3b4c5d"
	_, _ = nodeCall(t, n, "session.items", map[string]any{"session_id": other})
	h, _, known := n.runtimes.belongs(other)
	if h != nil || known {
		t.Fatalf("the bridge claimed %s", other)
	}
	if n.runtimes.ownerOf(orcaisotest.ChatUUID) == nil {
		t.Fatal("the bridge's own chat lost its owner")
	}
}

// A message goes to Orca's session with the envelope Orca checks; the same client_msg_id again is the same operation
// (Orca replays it); interrupting and modes are Orca's writes too.
func TestOrcaBridgeSendsInterruptsAndSetsModes(t *testing.T) {
	n, _, o := orcaBridgeNode(t)
	for range 2 {
		if _, err := nodeCall(t, n, "session.send", map[string]any{"session_id": orcaisotest.ChatUUID, "text": "run the tests",
			"client_msg_id": "m-1"}); err != nil {
			t.Fatal(err)
		}
	}
	sends := o.Fake.Params("agentSession.send")
	if len(sends) != 1 { // the node sends a client_msg_id once (sendsafe.go)
		t.Fatalf("%d sends", len(sends))
	}
	env := sends[0]["envelope"].(map[string]any)
	body := sends[0]["body"].(map[string]any)
	fields := map[string]any{"body": body, "delivery": "queue-if-active"}
	fp, _ := orcart.Fingerprint("agentSession.send", orcaisotest.ChatID, fields)
	if env["sessionId"] != orcaisotest.ChatID || env["expectedRuntimeFence"] != float64(3) || env["payloadFingerprint"] != fp {
		b, _ := json.Marshal(sends)
		t.Fatalf("sends %s", b)
	}
	if _, err := nodeCall(t, n, "session.interrupt", map[string]any{"session_id": orcaisotest.ChatUUID}); err != nil {
		t.Fatal(err)
	}
	if len(o.Fake.Params("agentSession.cancel")) != 1 {
		t.Error("no cancel")
	}
	if _, err := nodeCall(t, n, "session.modes", map[string]any{"session_id": orcaisotest.ChatUUID,
		"permission_mode": proto.ModeBypass, "effort": "max"}); err != nil {
		t.Fatal(err)
	}
	set := o.Fake.Params("agentSession.setOption")
	if len(set) != 2 || set[0]["key"] != "effort" || set[0]["value"] != "max" || set[1]["key"] != "permissionMode" ||
		set[1]["value"] != "full-access" {
		t.Fatalf("options %v", set)
	}
	if _, err := nodeCall(t, n, "session.modes", map[string]any{"session_id": orcaisotest.ChatUUID, "permission_mode": "plan"}); err != nil {
		t.Fatal(err) // Orca's interaction mode (orcabridge_controls_test.go)
	}
	if set = o.Fake.Params("agentSession.setOption"); len(set) != 3 || set[2]["key"] != "interactionMode" || set[2]["value"] != "plan" {
		t.Fatalf("options %v", set)
	}
}

// The detail is the tool's input as JSON, as Orca 1.4.246 sends a Bash approval.
const orcaApproval = `[{"itemId":"it-1","revision":2,"body":{"kind":"approval","title":"Allow Bash?",
"detail":"{\n  \"command\": \"rm -rf build\",\n  \"description\": \"Remove the build\"\n}",
"options":[{"id":"allow","label":"Allow"},{"id":"allowForSession","label":"Allow for this session"},{"id":"deny","label":"Deny"}],
"resolution":{"state":"pending"}}}]`

// Orca's pending approval is a Claude permission card on the phone; "always" answers with Orca's for-this-session
// option, at the prompt's revision.
func TestOrcaBridgeApprovalCard(t *testing.T) {
	_, hub, o := orcaBridgeNode(t)
	allow := true
	hub.mu.Lock()
	hub.resolve = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: &allow, Always: true} }
	hub.mu.Unlock()
	o.Set("blocked", orcaApproval)
	waitFor(t, "the answer in Orca", func() bool { return len(o.Answered("agentSession.respondToApproval")) > 0 })
	hub.mu.Lock()
	ix := hub.asked[0]
	hub.mu.Unlock()
	if ix.Kind != proto.IxPermission || ix.ToolName != "Bash" || ix.Summary != "rm -rf build" || ix.SessionID != orcaisotest.ChatUUID ||
		ix.Agent != "" || !strings.Contains(string(ix.ToolInput), `"description":"Remove the build"`) {
		t.Fatalf("card %+v", ix)
	}
	got := o.Answered("agentSession.respondToApproval")[0]
	if got["optionId"] != "allowForSession" || got["itemId"] != "it-1" || got["expectedRevision"] != float64(2) {
		t.Fatalf("answer %v", got)
	}
	o.Set("working", "[]")
	time.Sleep(200 * time.Millisecond)
	if n := len(o.Answered("agentSession.respondToApproval")); n != 1 {
		t.Errorf("answered %d times", n)
	}
}

// #3828: a subagent's approval blocks the row while the main agent works on (waiting for the subagent): the chat is
// blocked and the approval reaches the phone as a card of that subagent.
func TestOrcaBridgeSubagentApprovalCard(t *testing.T) {
	n, hub, o := orcaBridgeNode(t)
	release := make(chan struct{})
	hub.mu.Lock()
	hub.resolve = func(proto.Interaction) proto.Resolution { <-release; return proto.Resolution{Dismiss: true} }
	hub.mu.Unlock()
	defer close(release)
	o.With(func(o *orcaisotest.Chats) { o.Main = "working" })
	o.Set("blocked", strings.Replace(orcaApproval, `"revision":2,`, `"revision":2,"agentId":"sub-1",`, 1))
	waitFor(t, "the subagent's card", func() bool { hub.mu.Lock(); defer hub.mu.Unlock(); return len(hub.asked) > 0 })
	hub.mu.Lock()
	ix := hub.asked[0]
	hub.mu.Unlock()
	if ix.AgentID != "sub-1" || ix.SessionID != orcaisotest.ChatUUID || ix.Kind != proto.IxPermission {
		t.Fatalf("card %+v", ix)
	}
	if s := listed(t, n)[orcaisotest.ChatUUID]; s.Status != proto.StatusBlocked {
		t.Fatalf("status %s, want blocked", s.Status)
	}
}

// A card answered in Orca first leaves the phone.
func TestOrcaBridgeWithdrawsAnsweredCards(t *testing.T) {
	_, hub, o := orcaBridgeNode(t)
	release := make(chan struct{})
	hub.mu.Lock()
	hub.resolve = func(proto.Interaction) proto.Resolution { <-release; return proto.Resolution{Dismiss: true} }
	hub.mu.Unlock()
	defer close(release)
	o.Set("blocked", orcaApproval)
	waitFor(t, "the card", func() bool { hub.mu.Lock(); defer hub.mu.Unlock(); return len(hub.asked) > 0 })
	o.Set("working", "[]") // answered on the computer
	waitFor(t, "the card withdrawn", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return len(hub.cancels) == 1 && hub.cancels[0] == hub.asked[0].ID
	})
	if n := len(o.Answered("agentSession.respondToApproval")); n != 0 {
		t.Errorf("answered %d times", n)
	}
}

// A question's answers go back as Orca's question and option ids, a multi-select's labels joined with ", ", words
// that match no option as the written answer.
func TestOrcaBridgeQuestionCard(t *testing.T) {
	_, hub, o := orcaBridgeNode(t)
	hub.mu.Lock()
	hub.resolve = func(ix proto.Interaction) proto.Resolution {
		return proto.Resolution{Answers: map[string]string{"Which tests?": "Unit, E2E", "Where?": "staging-2"}}
	}
	hub.mu.Unlock()
	o.Set("blocked", `[{"itemId":"q-1","revision":1,"body":{"kind":"question","question":"Which tests?","options":[],
"questions":[{"id":"qa","question":"Which tests?","multiSelect":true,"options":[{"id":"u","label":"Unit"},{"id":"e","label":"E2E"}]},
{"id":"qb","question":"Where?","multiSelect":false,"options":[{"id":"s","label":"staging"}]}],"resolution":{"state":"pending"}}}]`)
	waitFor(t, "the answer in Orca", func() bool { return len(o.Answered("agentSession.respondToQuestion")) > 0 })
	hub.mu.Lock()
	ix := hub.asked[0]
	hub.mu.Unlock()
	if ix.Kind != proto.IxQuestion || len(ix.Questions) != 2 || !ix.Questions[0].MultiSelect || ix.Questions[0].Options[1].Label != "E2E" {
		t.Fatalf("card %+v", ix)
	}
	got, _ := json.Marshal(o.Answered("agentSession.respondToQuestion")[0]["answers"])
	if want := `[{"optionIds":["u","e"],"questionId":"qa"},{"optionIds":[],"other":"staging-2","questionId":"qb"}]`; string(got) != want {
		t.Fatalf("answers %s, want %s", got, want)
	}
}

// An answer Orca turns down is not lost: while Orca still waits on the approval, it goes on the phone again as a new
// card, which says in Orca's words why the last answer was not taken; the next answer goes to Orca.
func TestOrcaBridgeOffersARefusedAnswerAgain(t *testing.T) {
	_, hub, o := orcaBridgeNode(t)
	allow := true
	hub.mu.Lock()
	hub.resolve = func(proto.Interaction) proto.Resolution { return proto.Resolution{Allow: &allow} }
	hub.mu.Unlock()
	o.Fake.Handle("agentSession.respondToApproval", func(map[string]any) any {
		if len(o.Answered("agentSession.respondToApproval")) == 1 {
			return map[string]any{"ok": false, "refusal": map[string]any{"code": "agent_session_revision_stale",
				"message": "The request changed; answer it again."}}
		}
		return map[string]any{"ok": true, "value": map[string]any{}}
	})
	o.Set("blocked", orcaApproval)
	waitFor(t, "the second card", func() bool { hub.mu.Lock(); defer hub.mu.Unlock(); return len(hub.asked) >= 2 })
	waitFor(t, "the second answer in Orca", func() bool { return len(o.Answered("agentSession.respondToApproval")) >= 2 })
	hub.mu.Lock()
	first, second := hub.asked[0], hub.asked[1]
	hub.mu.Unlock()
	if first.ID == second.ID || first.Reason != "" || second.Reason != "The request changed; answer it again." ||
		second.Kind != proto.IxPermission || second.ToolName != "Bash" {
		t.Fatalf("cards %+v / %+v", first, second)
	}
	o.Set("working", "[]")
	polls := o.Fake.Count("worktree.ps")
	waitFor(t, "a few more refreshes", func() bool { return o.Fake.Count("worktree.ps") >= polls+3 })
	if n := len(o.Answered("agentSession.respondToApproval")); n != 2 {
		t.Errorf("answered %d times", n)
	}
}

// A question of five parts keeps all five answers: every one goes to Orca, none is cut off.
func TestOrcaBridgeKeepsEveryAnswer(t *testing.T) {
	_, hub, o := orcaBridgeNode(t)
	var qs []string
	answers := map[string]string{}
	for i := range 5 {
		q := "Question " + string(rune('A'+i)) + "?"
		qs = append(qs, `{"id":"q`+string(rune('a'+i))+`","question":"`+q+`","multiSelect":false,"options":[{"id":"y","label":"Yes"}]}`)
		answers[q] = "Yes"
	}
	hub.mu.Lock()
	hub.resolve = func(proto.Interaction) proto.Resolution { return proto.Resolution{Answers: answers} }
	hub.mu.Unlock()
	o.Set("blocked", `[{"itemId":"q-5","revision":1,"body":{"kind":"question","question":"Question A?","options":[],"questions":[`+
		strings.Join(qs, ",")+`],"resolution":{"state":"pending"}}}]`)
	waitFor(t, "the answer in Orca", func() bool { return len(o.Answered("agentSession.respondToQuestion")) > 0 })
	got := o.Answered("agentSession.respondToQuestion")[0]["answers"].([]any)
	if len(got) != 5 {
		t.Fatalf("%d answers: %v", len(got), got)
	}
}

func TestOrcaPlanModeChoiceIsAudited(t *testing.T) {
	_, hub, o := orcaBridgeNode(t)
	yes := true
	hub.mu.Lock()
	hub.resolve = func(proto.Interaction) proto.Resolution {
		return proto.Resolution{Approve: &yes, Mode: "bypassPermissions", ModeActor: &proto.ModeActor{Kind: "device", DeviceID: "d1", DeviceName: "Phone"}}
	}
	hub.mu.Unlock()
	plan := strings.Replace(orcaApproval, `"title":"Allow Bash?"`, `"title":"Approve plan?","subject":{"kind":"plan","text":"Inspect the project."}`, 1)
	o.Set("blocked", plan)
	waitFor(t, "the mode audit", func() bool { hub.mu.Lock(); defer hub.mu.Unlock(); return len(hub.modeSets) > 0 })
	hub.mu.Lock()
	events := append([]proto.ModeSetEvent(nil), hub.modeSets...)
	hub.mu.Unlock()
	if len(events) != 1 || events[0].SessionID != orcaisotest.ChatUUID || events[0].From != "acceptEdits" || events[0].To != "bypassPermissions" || events[0].Actor.DeviceID != "d1" {
		t.Fatalf("audit: %+v", events)
	}
	set := o.Fake.Params("agentSession.setOption")
	if len(set) != 1 || set[0]["value"] != "full-access" {
		t.Fatalf("mode not applied: %+v", set)
	}
}
