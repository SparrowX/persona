package t3code

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestT3CodeServerStateNeedsLoopbackAndALiveProcess(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "userdata"), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(origin string) {
		st, _ := json.Marshal(map[string]any{"version": 1, "pid": os.Getpid(), "port": 3773, "origin": origin, "serverVersion": "0.1.11"})
		if err := os.WriteFile(filepath.Join(home, "userdata", "server-runtime.json"), st, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	swap(t, &Alive, func(int) bool { return true })
	for origin, want := range map[string]bool{
		"http://127.0.0.1:3773": true,
		"http://localhost:3773": true,
		"http://[::1]:3773":     true,
		"http://192.0.2.7:3773": false, // the bridge sends its session only to this computer
		"https://127.0.0.1:1":   false,
		"":                      false,
		// User info that names this computer while the request goes elsewhere (the session token would leave it).
		"http://localhost:80@evil.example":      false,
		"http://127.0.0.1:1@evil.example":       false,
		"http://localhost:3773@evil.example:80": false,
		"http://[::1]:3773@evil.example":        false,
	} {
		write(origin)
		if _, ok := t3codeServerOf(home); ok != want {
			t.Errorf("origin %q: found %v, want %v", origin, ok, want)
		}
	}
	write("http://127.0.0.1:3773")
	Alive = func(int) bool { return false }
	if _, ok := t3codeServerOf(home); ok {
		t.Error("a server whose process is gone is still found")
	}
}

// The MCP endpoint is built from the parsed origin, and only for a plain http origin on this computer: nothing in the
// origin may send the request, and with it the bridge's session token, anywhere else.
func TestT3CodeMCPEndpointOnlyForAPlainLoopbackOrigin(t *testing.T) {
	for origin, want := range map[string]string{
		"http://127.0.0.1:3773":  "http://127.0.0.1:3773/mcp",
		"http://127.0.0.1:3773/": "http://127.0.0.1:3773/mcp",
		"http://localhost:3773":  "http://localhost:3773/mcp",
		"http://[::1]:3773":      "http://[::1]:3773/mcp",
		"http://127.0.0.1":       "http://127.0.0.1/mcp",
		"http://127.8.9.10:3773": "http://127.8.9.10:3773/mcp",
		// User info: the host the request goes to is the one after the @.
		"http://localhost:80@evil.example":      "",
		"http://127.0.0.1:1@evil.example":       "",
		"http://localhost:3773@evil.example:80": "",
		"http://[::1]:3773@evil.example":        "",
		"http://user@127.0.0.1:3773":            "", // loopback, but no user info is ever expected
		"http://user:pass@localhost:3773":       "",
		// Not this computer, or not plain http.
		"http://evil.example:3773":           "",
		"http://192.0.2.7:3773":              "",
		"http://localhost.evil.example:3773": "",
		"http://127.0.0.1.evil.example":      "",
		"https://127.0.0.1:3773":             "",
		"HTTP://127.0.0.1:3773":              "http://127.0.0.1:3773/mcp", // the scheme is case-insensitive and parsed lower
		"ws://127.0.0.1:3773":                "",
		"http:127.0.0.1:3773":                "",
		"//127.0.0.1:3773":                   "",
		"127.0.0.1:3773":                     "",
		"":                                   "",
		// Anything after the host that the endpoint would have been joined onto.
		"http://127.0.0.1:3773/evil":           "",
		"http://127.0.0.1:3773?x=1":            "",
		"http://127.0.0.1:3773?":               "",
		"http://127.0.0.1:3773#frag":           "",
		"http://127.0.0.1:3773/%2e%2e":         "",
		"http://localhost:x@evil.example":      "",
		"http://127.0.0.1:3773\\@evil.example": "",
		"http://[::1%25eth0]:3773":             "",
	} {
		got, ok := t3codeMCPEndpoint(origin)
		if ok != (want != "") || got != want {
			t.Errorf("origin %q: endpoint %q (ok %v), want %q", origin, got, ok, want)
		}
	}
}

// A thread T3 Code launched for an MCP caller, every `t3 thread start` among them, has the id "mcp:<uuid>", and ":" is
// not a session id's: its session id has "_" for it and a hash of the id after, so it is started, listed and sent to
// like any other, and two thread ids never share a session id.
func TestT3CodeThreadsLaunchedForMCPCallers(t *testing.T) {
	for id, want := range map[string]string{
		"thr-1":                                "t3code-thr-1",
		"5c62a1e0-1f2b-4c3d-8e9f-0a1b2c3d4e5f": "t3code-5c62a1e0-1f2b-4c3d-8e9f-0a1b2c3d4e5f", // unchanged where valid
		"":                                     "",
	} {
		if got := t3codeSessionID(id); got != want {
			t.Errorf("%q: %q, want %q", id, got, want)
		}
	}
	const launched = "mcp:9a8b7c6d-1e2f-4a3b-8c4d-5e6f7a8b9c0d"
	sid := t3codeSessionID(launched)
	if !strings.HasPrefix(sid, "t3code-mcp_9a8b7c6d-") || !runtimeIDRe.MatchString(sid) || sid == t3codeSessionID("mcp_9a8b7c6d-1e2f-4a3b-8c4d-5e6f7a8b9c0d") {
		t.Fatalf("session id of %q = %q", launched, sid)
	}

	f := newFakeT3Code(t)
	f.startID = launched
	h := startBridgeHost(t, f, nil)
	waitFor(t, "T3 Code threads listed", func() bool { return h.sessions()["t3code-thr-1"].SessionID != "" })
	raw, err := h.call(t, "session.start", map[string]any{"cwd": "/code/demo", "prompt": "Hello T3"})
	if err != nil {
		t.Fatalf("a start T3 Code launches as %q: %v", launched, err)
	}
	var started struct {
		Session proto.Session `json:"session"`
	}
	_ = json.Unmarshal(raw, &started)
	if started.Session.SessionID != sid {
		t.Fatalf("started = %q, want %q", started.Session.SessionID, sid)
	}
	f.mu.Lock()
	f.threads = append(t3codeFakeThreads(), map[string]any{"threadId": launched, "projectId": "proj-1", "title": "Hello T3",
		"status": "running", "providerInstanceId": "codex", "model": "gpt-5", "runtimeMode": "full-access",
		"interactionMode": "default", "itemCount": 1, "updatedAt": "2026-11-20T11:00:00.000Z"})
	calls := f.listCalls
	f.mu.Unlock()
	waitFor(t, "two refreshes", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.listCalls >= calls+2 })
	if s := h.sessions()[sid]; s.Title != "Hello T3" || s.Agent != "codex" {
		t.Fatalf("the launched thread listed as %+v", s)
	}
	if _, err := h.call(t, "session.send", map[string]any{"session_id": sid, "text": "and the tests"}); err != nil {
		t.Fatalf("a message to it: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sends) != 1 || f.sends[0] != launched+" and the tests" {
		t.Errorf("sends = %q", f.sends)
	}
}

func TestT3CodeMappings(t *testing.T) {
	for in, want := range map[[2]string]string{
		{"approval-required", "default"}: "default",
		{"auto-accept-edits", "default"}: "acceptEdits",
		{"auto", "default"}:              "auto",
		{"full-access", "default"}:       proto.ModeBypass,
		{"full-access", "plan"}:          "plan",
		{"", ""}:                         "",
	} {
		if got := t3codeMode(in[0], in[1]); got != want {
			t.Errorf("t3codeMode(%q, %q) = %q, want %q", in[0], in[1], got, want)
		}
	}
	for in, want := range map[string]string{"claudeAgent": "claude", "codex": "codex", "opencode": "opencode", "pi": "pi", "": "codex"} {
		if got := t3codeAgent(in); got != want {
			t.Errorf("t3codeAgent(%q) = %q, want %q", in, got, want)
		}
	}
	if t3codeSessionID("") != "" || t3codeSessionID("thr_1") != "t3code-thr_1" || t3codeSessionID(strings.Repeat("x", 130)) != "" {
		t.Error("t3codeSessionID")
	}
	if sid := t3codeSessionID("odd id"); !strings.HasPrefix(sid, "t3code-odd_id-") || !runtimeIDRe.MatchString(sid) {
		t.Errorf("t3codeSessionID(%q) = %q", "odd id", sid)
	}
}

// A start with no first message (the apps' New Agent sends it as an ordinary message once the session is there) opens a
// session that waits for it, and that message starts the T3 thread, which goes on under the same session id.
func TestT3CodeStartWithoutFirstMessageWaitsForIt(t *testing.T) {
	f := newFakeT3Code(t)
	h := startBridgeHost(t, f, nil)
	waitFor(t, "T3 Code threads listed", func() bool { return h.sessions()["t3code-thr-1"].SessionID != "" })

	raw, err := h.call(t, "session.start", map[string]any{"cwd": "/code/demo/src", "launcher": "claude"})
	if err != nil {
		t.Fatalf("a start with no first message: %v", err)
	}
	var started struct {
		Session proto.Session `json:"session"`
	}
	_ = json.Unmarshal(raw, &started)
	sid := started.Session.SessionID
	if !strings.HasPrefix(sid, "t3code-") || started.Session.Status != proto.StatusIdle || started.Session.Cwd != "/code/demo" ||
		started.Session.Title != "Demo App" {
		t.Fatalf("waiting session = %+v", started.Session)
	}
	f.mu.Lock()
	calls := f.listCalls
	starts := len(f.starts)
	f.mu.Unlock()
	if starts != 0 {
		t.Fatalf("a thread was started with no message: %q", f.starts)
	}
	waitFor(t, "two refreshes", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.listCalls >= calls+2 })
	if s := h.sessions()[sid]; s.SessionID != sid || s.Status != proto.StatusIdle {
		t.Fatalf("the waiting session after a refresh = %+v, want it still listed", s)
	}
	raw, err = h.call(t, "session.items", map[string]any{"session_id": sid, "limit": 50})
	if err != nil {
		t.Fatalf("reading the waiting session: %v", err)
	}
	var page struct {
		Items []proto.Item `json:"items"`
	}
	_ = json.Unmarshal(raw, &page)
	if len(page.Items) != 0 {
		t.Fatalf("waiting items = %+v", page.Items)
	}

	if _, err := h.call(t, "session.send", map[string]any{"session_id": sid, "text": "Hello T3", "client_msg_id": "first-1"}); err != nil {
		t.Fatalf("the first message: %v", err)
	}
	f.mu.Lock()
	f.threads = append(t3codeFakeThreads(), map[string]any{"threadId": "thr-new", "projectId": "proj-1", "title": "Hello T3",
		"status": "running", "providerInstanceId": "claudeAgent", "model": "claude-sonnet", "runtimeMode": "full-access",
		"interactionMode": "default", "itemCount": 1, "updatedAt": "2026-11-20T11:00:00.000Z"})
	f.mu.Unlock()
	if _, err := h.call(t, "session.send", map[string]any{"session_id": sid, "text": "and the tests", "client_msg_id": "next-1"}); err != nil {
		t.Fatalf("the next message: %v", err)
	}
	waitFor(t, "the thread under the waiting session's id", func() bool {
		m := h.sessions()
		return m[sid].Title == "Hello T3" && m[sid].Agent == "claude" && m["t3code-thr-new"].SessionID == ""
	})
	if _, err := h.call(t, "session.items", map[string]any{"session_id": sid, "limit": 50}); err != nil {
		t.Fatalf("reading the started thread: %v", err)
	}
	f.mu.Lock()
	if len(f.starts) != 1 || f.starts[0] != "proj-1 Hello T3" {
		t.Errorf("starts = %q", f.starts)
	}
	if len(f.sends) != 1 || f.sends[0] != "thr-new and the tests" {
		t.Errorf("sends = %q", f.sends)
	}
	f.mu.Unlock()

	if _, err := h.call(t, "session.start", map[string]any{"cwd": "/elsewhere"}); err == nil {
		t.Fatal("a start outside every T3 project was taken")
	}
	raw, err = h.call(t, "session.start", map[string]any{"cwd": "/code/demo"})
	if err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal(raw, &started)
	if _, err := h.call(t, "session.close", map[string]any{"session_id": started.Session.SessionID}); err != nil {
		t.Fatalf("closing a waiting session: %v", err)
	}
	if _, err := h.call(t, "session.send", map[string]any{"session_id": started.Session.SessionID, "text": "too late"}); err == nil {
		t.Fatal("a message to a closed waiting session was taken")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.starts) != 1 {
		t.Errorf("a closed waiting session started a thread: %q", f.starts)
	}
}

// A message's pictures go to T3 Code through its MCP tools (t3codebridge_pictures.go): uploaded, then sent to the thread
// with the message's text, or starting a thread with it. They are sent with a session signed in for that message at
// full access (the session the bridge reads with is held to approval-required, below T3 Code's default full access),
// revoked once the message is sent.
func TestT3CodeSendsPictures(t *testing.T) {
	f := newFakeT3Code(t)
	h := startBridgeHost(t, f, nil)
	waitFor(t, "T3 Code threads listed", func() bool { return h.sessions()["t3code-thr-1"].SessionID != "" })

	pic := func(mime, data string) map[string]any {
		return map[string]any{"mime": mime, "data": base64.StdEncoding.EncodeToString([]byte(data))}
	}
	png, jpeg := "\x89PNG\r\n\x1a\nred", "\xff\xd8\xffblue"
	signedIn := func() (pairings, revoked []string, live int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		return append([]string{}, f.pairings...), append([]string{}, f.revoked...), len(f.full)
	}

	// To a full-access thread: text and two pictures.
	if _, err := h.call(t, "session.send", map[string]any{"session_id": "t3code-thr-1", "text": "what is on these",
		"images": []any{pic("image/png", png), pic("image/jpeg", jpeg)}}); err != nil {
		t.Fatalf("a message with pictures: %v", err)
	}
	pairings, revoked, live := signedIn()
	if len(pairings) != 1 || !strings.HasPrefix(pairings[0], "Persona pictures ") || !slices.Contains(revoked, "sess-full-1") || live != 0 {
		t.Fatalf("pairings = %q, revoked = %q, full-access sessions left = %d: want one sign-in, revoked after", pairings, revoked, live)
	}
	// Pictures only, to the same thread: no message.
	if _, err := h.call(t, "session.send", map[string]any{"session_id": "t3code-thr-1",
		"images": []any{pic("image/jpg", jpeg)}}); err != nil {
		t.Fatalf("pictures with no text: %v", err)
	}
	// A start with no first message (the apps' New Agent), then a first message of a picture only.
	raw, err := h.call(t, "session.start", map[string]any{"cwd": "/code/demo"})
	if err != nil {
		t.Fatal(err)
	}
	var started struct {
		Session proto.Session `json:"session"`
	}
	_ = json.Unmarshal(raw, &started)
	if _, err := h.call(t, "session.send", map[string]any{"session_id": started.Session.SessionID,
		"images": []any{pic("", jpeg)}}); err != nil {
		t.Fatalf("a first message of a picture: %v", err)
	}

	f.mu.Lock()
	wantPictured := []string{"thr-1 what is on these picture-1.png:" + png + " picture-2.jpg:" + jpeg, "thr-1  picture-1.jpg:" + jpeg}
	if !slices.Equal(f.pictured, wantPictured) {
		t.Errorf("sent with pictures = %q, want %q", f.pictured, wantPictured)
	}
	wantLaunched := []string{"proj-1 Pictures  picture-1.jpg:" + jpeg}
	if !slices.Equal(f.launched, wantLaunched) {
		t.Errorf("launched = %q, want %q", f.launched, wantLaunched)
	}
	if len(f.sends) != 0 || len(f.starts) != 0 {
		t.Errorf("pictures went to the text-only command line: sends = %q, starts = %q", f.sends, f.starts)
	}
	if len(f.pairings) != 3 || len(f.full) != 0 || len(f.discarded) != 0 {
		t.Errorf("pairings = %q, full-access sessions left = %d, discarded = %q", f.pairings, len(f.full), f.discarded)
	}
	f.refuseSend = true
	f.mu.Unlock()

	// A send T3 Code refuses: the uploads are discarded and the session still revoked.
	if _, err := h.call(t, "session.send", map[string]any{"session_id": "t3code-thr-1", "text": "again",
		"images": []any{pic("image/png", png)}}); err == nil || !strings.Contains(err.Error(), "Unarchive") {
		t.Fatalf("a refused send: %v, want T3 Code's refusal", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.discarded) != 1 || f.discarded[0] != "pending-5" || len(f.full) != 0 || len(f.pictured) != 2 {
		t.Errorf("after a refused send: discarded = %q, full-access sessions left = %d, sent = %q", f.discarded, len(f.full), f.pictured)
	}
}

// A start handed its first message with pictures (the bridge's session.start; the node hands a start's pictures only to
// Antigravity and names saved files in the prompt for the others) starts the thread with them, as t3 thread start
// would: the deepest project holding the folder, the message's first line as its title.
func TestT3CodeStartsWithPictures(t *testing.T) {
	f := newFakeT3Code(t)
	useFakeT3Code(t, f)
	m := newT3CodeMCP(f.srv.URL+"/mcp", f.token)
	if err := m.initialize(context.Background()); err != nil {
		t.Fatal(err)
	}
	b := newT3CodeBridge(m, nil, t.Logf)
	b.namesAtLaunch = m.toolTakes(context.Background(), "t3_thread_launch", "generateTitle") // as run
	b.projects = map[string]t3codeProject{
		"proj-1": {ID: "proj-1", Title: "Demo App", WorkspaceRoot: "/code/demo"},
		"proj-2": {ID: "proj-2", Title: "Demo App Docs", WorkspaceRoot: "/code/demo/docs"},
	}
	png := "\x89PNG\r\n\x1a\nred"
	params, _ := json.Marshal(map[string]any{"cwd": "/code/demo/docs/guide", "prompt": "Read the chart\nthen fix the guide",
		"images": []map[string]any{{"mime": "image/png", "data": base64.StdEncoding.EncodeToString([]byte(png))}}})
	res, err := b.request(context.Background(), "session.start", params)
	if err != nil {
		t.Fatalf("a start with a picture: %v", err)
	}
	row, _ := res.(map[string]any)["session"].(map[string]any)
	if row["session_id"] != t3codeSessionID(t3codeFakeLaunched) || row["title"] != "Read the chart" || row["started_by_persona"] != true {
		t.Fatalf("started = %v", row)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	want := []string{"proj-2 Read the chart Read the chart\nthen fix the guide picture-1.png:" + png}
	if !slices.Equal(f.launched, want) || len(f.starts) != 0 || len(f.full) != 0 {
		t.Errorf("launched = %q (want %q), command-line starts = %q, full-access sessions left = %d", f.launched, want, f.starts, len(f.full))
	}
}

// Pictures T3 Code does not take refuse the message before anything is sent, never answered ok after dropping them
// (#11084).
func TestT3CodeRefusesPicturesItCannotTake(t *testing.T) {
	b := newT3CodeBridge(nil, nil, t.Logf)
	png := base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nred"))
	nine := make([]map[string]any, 9)
	for i := range nine {
		nine[i] = map[string]any{"mime": "image/png", "data": png}
	}
	big := base64.StdEncoding.EncodeToString(append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 10<<20)...))
	for name, images := range map[string][]map[string]any{
		"nine pictures": nine,
		"HEIC":          {{"mime": "image/heic", "data": base64.StdEncoding.EncodeToString([]byte("....ftypheic"))}},
		"not base64":    {{"mime": "image/png", "data": "%%%"}},
		"no data":       {{"mime": "image/png", "data": ""}},
		"over 10 MB":    {{"mime": "image/png", "data": big}},
	} {
		for _, method := range []string{"session.send", "session.start"} {
			params, _ := json.Marshal(map[string]any{"session_id": "t3code-thr-1", "text": "read this", "prompt": "read this",
				"cwd": "/code/demo", "images": images})
			_, err := b.request(context.Background(), method, params)
			var rpcErr *rpc.Error
			if !errors.As(err, &rpcErr) || rpcErr.Code != "image_input_unsupported" {
				t.Errorf("%s, %s: %v, want image_input_unsupported", name, method, err)
			}
		}
	}
}

func TestT3CodeItemsShowToolsAndQuestionsReadably(t *testing.T) {
	item := func(typ, text string) proto.Item {
		t.Helper()
		it, ok := t3codeItem(t3codeTimelineItem{Position: 3, ItemID: "i3", Type: typ, Status: "running", Text: &text,
			UpdatedAt: "2026-11-20T09:59:03.000Z"})
		if !ok {
			t.Fatalf("%s item dropped", typ)
		}
		return it
	}

	ask := item("dynamic_tool", `{"toolName": "AskUserQuestion", "input": {"questions": [{"question": "Which folder should it scan?",
		"header": "Folder", "options": [{"label": "A new one", "description": "Only what you save there"}], "multiSelect": false}]}}`)
	if ask.Kind != proto.KindToolUse || ask.ToolName != "AskUserQuestion" || ask.Text != "" ||
		!strings.Contains(string(ask.ToolInput), `"Which folder should it scan?"`) {
		t.Fatalf("AskUserQuestion call = %+v", ask)
	}
	if it := item("dynamic_tool", `{"toolName": "ToolSearch", "input": {"query": "select:x"}, "output": "found x"}`); it.ToolName != "ToolSearch" ||
		it.Text != "found x" || string(it.ToolInput) != `{"query": "select:x"}` {
		t.Fatalf("call with a text output = %+v", it)
	}
	if it := item("dynamic_tool", `{"toolName": "mcp__docs__search", "input": {}, "output": {"hits": 2}}`); it.ToolName != "mcp__docs__search" ||
		it.Text != "{\n  \"hits\": 2\n}" {
		t.Fatalf("call with a structured output = %+v", it)
	}
	cut := `{"toolName": "Bash", "input": {"command": "ls`
	if it := item("dynamic_tool", cut); it.ToolName != "Tool" || it.Text != cut || it.ToolInput != nil {
		t.Fatalf("a page cut short = %+v", it)
	}

	questions := `[{"id": "q1", "header": "Folder", "question": "Which folder should it scan?", "options": [
		{"label": "A new one (Recommended)", "description": "Only what you save there"}, {"label": "Default", "description": ""}],
		"multiSelect": false}, {"id": "q2", "header": "Kinds", "question": "Kinds", "options": [{"label": "Video", "description": "Clips"}],
		"multiSelect": true}]`
	pending := item("user_input_request", questions)
	want := "Folder\nWhich folder should it scan?\n· A new one (Recommended) — Only what you save there\n· Default\n\nKinds\n· Video — Clips"
	if pending.Kind != proto.KindNotice || pending.Text != want {
		t.Fatalf("waiting question = %q, want %q", pending.Text, want)
	}
	answered := item("user_input_request", `{"answers": {"q1": "A new one (Recommended)", "q2": ["Video", "Audio"]}, "questions": `+questions+`}`)
	want = "Folder\nWhich folder should it scan?\n→ A new one (Recommended)\n\nKinds\n→ Video, Audio"
	if answered.Text != want {
		t.Fatalf("answered question = %q, want %q", answered.Text, want)
	}
	if it := item("user_input_request", `[{"id": "q1", "quest`); it.Text != `[{"id": "q1", "quest` {
		t.Fatalf("a page cut short = %q", it.Text)
	}
}

// A card's answers go back to T3 Code keyed by question id, as option values where an option has one, a multi-select
// as a list, and typed text only where the question takes it.
func TestT3CodeAnswersFromACard(t *testing.T) {
	var questions []t3codeQuestion
	if err := json.Unmarshal([]byte(`[
		{"id": "q1", "question": "Which folder?", "options": [{"label": "A new one", "description": "", "value": "new"}, {"label": "Default", "description": ""}]},
		{"id": "q2", "question": "Which kinds?", "multiSelect": true, "options": [{"label": "Video", "description": ""}, {"label": "Audio", "description": ""}]},
		{"id": "q3", "question": "Keep the originals?", "allowCustomAnswer": false, "options": [{"label": "Yes", "description": ""}]},
		{"id": "q4", "question": "Anything else?", "options": []},
		{"id": "q5", "header": "Size", "question": "", "multiSelect": true, "options": [{"label": "Small", "description": ""}]},
		{"id": "q6", "question": "Unanswered", "options": []}
	]`), &questions); err != nil {
		t.Fatal(err)
	}
	got := t3codeAnswers(questions, map[string]string{
		"Which folder?":       "A new one",
		"Which kinds?":        "Video, Audio",
		"Keep the originals?": "Only the best ones",
		"Anything else?":      "  Name it Saved  ",
		"Size":                "Whatever fits",
	})
	raw, _ := json.Marshal(got)
	if want := `{"q1":"new","q2":["Video","Audio"],"q4":"Name it Saved","q5":"Whatever fits"}`; string(raw) != want {
		t.Fatalf("answers = %s, want %s", raw, want)
	}
	ix := t3codeInteraction("t3code-thr-3", questions)
	if ix == nil || ix.Kind != proto.IxQuestion || len(ix.Questions) != 6 || ix.Questions[4].Question != "Size" ||
		ix.Questions[4].Header != "" || !ix.Questions[1].MultiSelect || ix.Questions[0].Options[0].Label != "A new one" {
		t.Fatalf("card = %+v", ix)
	}
	if t3codeInteraction("t3code-thr-3", nil) != nil {
		t.Fatal("a card without questions")
	}
}

// An option's preview (Claude Code's AskUserQuestion preview, which T3 Code passes on) reaches the card as drawn.
func TestT3CodeCardKeepsOptionPreviews(t *testing.T) {
	var questions []t3codeQuestion
	if err := json.Unmarshal([]byte(`[{"id": "q1", "header": "Rule", "question": "Which rule?", "options": [
		{"label": "Show it", "description": "Parent shows done", "preview": "● Parent 0/4\n  ● Child  done\n  ○ Other  not started"},
		{"label": "Keep it", "description": "No change"}]}]`), &questions); err != nil {
		t.Fatal(err)
	}
	ix := t3codeInteraction("t3code-thr-1", questions)
	if ix == nil || len(ix.Questions) != 1 || len(ix.Questions[0].Options) != 2 {
		t.Fatalf("card = %+v", ix)
	}
	opts := ix.Questions[0].Options
	if opts[0].Preview != "● Parent 0/4\n  ● Child  done\n  ○ Other  not started" || opts[1].Preview != "" {
		t.Fatalf("previews = %q, %q", opts[0].Preview, opts[1].Preview)
	}
}

// t3codeQuestionThreads: a full-access thread and an approval-required one, both running.
func t3codeQuestionThreads() []map[string]any {
	return []map[string]any{
		{"threadId": "thr-1", "projectId": "proj-1", "title": "Tidy the build", "status": "running",
			"providerInstanceId": "claudeAgent", "model": "claude-sonnet", "runtimeMode": "full-access",
			"interactionMode": "default", "itemCount": 5, "updatedAt": "2026-11-20T10:00:00.000Z"},
		{"threadId": "thr-3", "projectId": "proj-1", "title": "Save the clips", "status": "running",
			"providerInstanceId": "claudeAgent", "model": "claude-sonnet", "runtimeMode": "approval-required",
			"interactionMode": "default", "itemCount": 5, "updatedAt": "2026-11-20T10:00:00.000Z"},
	}
}

func t3codeFakeQuestions() []t3codeQuestion {
	var qs []t3codeQuestion
	_ = json.Unmarshal([]byte(`[
		{"id": "q1", "header": "Folder", "question": "Which folder should it scan?", "options": [
			{"label": "A new one", "description": "Only what you save there", "value": "new"},
			{"label": "Default", "description": "Everything you save"}]},
		{"id": "q2", "header": "Kinds", "question": "Which kinds?", "multiSelect": true, "options": [
			{"label": "Video", "description": ""}, {"label": "Audio", "description": ""}]}]`), &qs)
	return qs
}

// A thread that asks shows as Needs you while it waits, though its run keeps running in T3 Code, and its question
// becomes a card whose answer goes back to T3 Code: in a thread at approval-required with the bridge's own session, in
// a full-access one with a full-access session signed in for that answer, as T3 Code refuses the bridge's there.
func TestT3CodeQuestionsAreNeedsYouAndAnsweredFromACard(t *testing.T) {
	f := newFakeT3Code(t)
	f.threads = t3codeQuestionThreads()
	f.questions["thr-1"], f.questions["thr-3"] = []string{"req-full"}, []string{"req-1"}
	f.asked["req-full"], f.asked["req-1"] = t3codeFakeQuestions(), t3codeFakeQuestions()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	h := startBridgeHost(t, f, func(ctx context.Context, ix proto.Interaction) proto.Resolution {
		select {
		case <-release:
		case <-ctx.Done():
			return proto.Resolution{Dismiss: true}
		}
		return proto.Resolution{Answers: map[string]string{"Which folder should it scan?": "A new one", "Which kinds?": "Video, Audio"}}
	})

	waitFor(t, "both threads as Needs you", func() bool {
		m := h.sessions()
		return m["t3code-thr-1"].Status == proto.StatusBlocked && m["t3code-thr-3"].Status == proto.StatusBlocked
	})
	waitFor(t, "both threads' cards", func() bool { return len(h.askedCards()) == 2 })
	// A message typed instead waits in T3 Code behind the turn that asks: the send says it only queued.
	sent := func(sid string) map[string]any {
		t.Helper()
		raw, err := h.call(t, "session.send", map[string]any{"session_id": sid, "text": "use the new folder", "client_msg_id": "m-" + sid})
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		_ = json.Unmarshal(raw, &m)
		return m
	}
	if m := sent("t3code-thr-1"); m["ok"] != true || m["queued"] != true {
		t.Fatalf("a message to a thread waiting on its question: %v, want it queued", m)
	}
	release <- struct{}{}
	release <- struct{}{}
	waitFor(t, "the answers in T3 Code", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.responds) == 2
	})
	waitFor(t, "the answered threads back at work", func() bool {
		m := h.sessions()
		return m["t3code-thr-1"].Status == proto.StatusWorking && m["t3code-thr-3"].Status == proto.StatusWorking
	})

	f.mu.Lock()
	slices.Sort(f.responds)
	want := []string{`thr-1 req-full {"q1":"new","q2":["Video","Audio"]}`, `thr-3 req-1 {"q1":"new","q2":["Video","Audio"]}`}
	if !slices.Equal(f.responds, want) {
		t.Errorf("responds = %q, want %q", f.responds, want)
	}
	if !slices.Equal(f.fullCalls, []string{"t3_pending_request respond thr-1"}) || len(f.pairings) != 1 || len(f.full) != 0 {
		t.Errorf("full-access calls = %q, pairings = %q, sessions left = %d: want only thr-1's answer, signed in once and revoked",
			f.fullCalls, f.pairings, len(f.full))
	}
	f.threads[1]["status"] = "completed"
	f.mu.Unlock()
	if m := sent("t3code-thr-3"); m["ok"] != true || m["queued"] != nil {
		t.Fatalf("a message to a thread at rest: %v, want it delivered", m)
	}
	cards := h.askedCards()
	slices.SortFunc(cards, func(a, b proto.Interaction) int { return strings.Compare(a.SessionID, b.SessionID) })
	if c := cards[1]; c.ID != t3codeAskID("thr-3", "req-1") || c.SessionID != "t3code-thr-3" || c.Kind != proto.IxQuestion ||
		len(c.Questions) != 2 || c.Questions[0].Header != "Folder" || c.Questions[0].Options[1].Description != "Everything you save" {
		t.Fatalf("card = %+v", c)
	}
	if c := cards[0]; c.ID != t3codeAskID("thr-1", "req-full") || c.SessionID != "t3code-thr-1" || len(c.Questions) != 2 {
		t.Fatalf("full-access thread's card = %+v", c)
	}
}

// T3 Code takes an answer and a stop in a full-access thread only from a caller whose ceiling covers full access, and
// refuses the bridge's own session (held to approval-required) both. So the card's answer and Stop each go with a
// full-access session signed in for them and revoked after, while the threads are listed and read with the bridge's
// own session: no sign-in for a refresh (#17893).
func TestT3CodeFullAccessThreadAnsweredAndStoppedFromThePhone(t *testing.T) {
	f := newFakeT3Code(t)
	f.threads = t3codeQuestionThreads()[:1] // thr-1, full access
	f.questions["thr-1"] = []string{"req-full"}
	f.asked["req-full"] = t3codeFakeQuestions()

	// The bridge's own session: T3 Code lists and reads the question for it, but refuses its answer and its stop.
	own := newT3CodeMCP(f.srv.URL+"/mcp", f.token)
	ctx := context.Background()
	if err := own.initialize(ctx); err != nil {
		t.Fatal(err)
	}
	var listedReqs struct {
		RequestIDs []string `json:"requestIds"`
	}
	if err := own.call(ctx, "t3_pending_request", map[string]any{"action": "list", "threadId": "thr-1"}, &listedReqs); err != nil ||
		!slices.Equal(listedReqs.RequestIDs, []string{"req-full"}) {
		t.Fatalf("listing with the bridge's session: %v %q", err, listedReqs.RequestIDs)
	}
	err := own.call(ctx, "t3_pending_request", map[string]any{"action": "respond", "threadId": "thr-1", "requestId": "req-full",
		"answers": map[string]any{"q1": "new"}}, nil)
	if !t3codeEscalationDenied(err) {
		t.Fatalf("answering with the bridge's session: %v, want runtime_mode_escalation_denied", err)
	}
	if err := own.call(ctx, "t3_thread_interrupt", map[string]any{"threadId": "thr-1", "stop": true}, nil); !t3codeEscalationDenied(err) {
		t.Fatalf("stopping with the bridge's session: %v, want runtime_mode_escalation_denied", err)
	}
	own.close()

	h := startBridgeHost(t, f, func(_ context.Context, _ proto.Interaction) proto.Resolution {
		return proto.Resolution{Answers: map[string]string{"Which folder should it scan?": "Default", "Which kinds?": "Audio"}}
	})
	waitFor(t, "the full-access thread's card", func() bool { return len(h.askedCards()) == 1 })
	if c := h.askedCards()[0]; c.SessionID != "t3code-thr-1" || c.ID != t3codeAskID("thr-1", "req-full") {
		t.Fatalf("card = %+v", c)
	}
	waitFor(t, "the answer in T3 Code", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.responds) == 1
	})
	waitFor(t, "the answered thread back at work", func() bool { return h.sessions()["t3code-thr-1"].Status == proto.StatusWorking })
	if _, err := h.call(t, "session.interrupt", map[string]any{"session_id": "t3code-thr-1"}); err != nil {
		t.Fatalf("Stop on the full-access thread: %v", err)
	}
	f.mu.Lock()
	seen := f.listCalls
	f.mu.Unlock()
	waitFor(t, "a few more refreshes", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.listCalls >= seen+5
	})

	f.mu.Lock()
	defer f.mu.Unlock()
	if want := `thr-1 req-full {"q1":"Default","q2":["Audio"]}`; len(f.responds) != 1 || f.responds[0] != want {
		t.Errorf("responds = %q, want %q", f.responds, want)
	}
	if !slices.Equal(f.interrupts, []string{"thr-1"}) {
		t.Errorf("interrupts = %q", f.interrupts)
	}
	if want := []string{"t3_pending_request respond thr-1", "t3_thread_interrupt thr-1"}; !slices.Equal(f.fullCalls, want) {
		t.Errorf("full-access calls = %q, want %q: lists and reads go with the bridge's own session", f.fullCalls, want)
	}
	if len(f.pairings) != 2 || !strings.HasPrefix(f.pairings[0], "Persona answer ") || !strings.HasPrefix(f.pairings[1], "Persona stop ") {
		t.Errorf("pairings = %q, want one sign-in for the answer and one for the stop", f.pairings)
	}
	if !slices.Contains(f.revoked, "sess-full-1") || !slices.Contains(f.revoked, "sess-full-2") || len(f.full) != 0 {
		t.Errorf("revoked = %q, full-access sessions left = %d: want both revoked", f.revoked, len(f.full))
	}
}

// An answer T3 Code does not take leaves the phone something: the question asks again on a new card, once; when that
// answer fails too, the question is left to T3 Code, its thread Needs you, and no card comes back.
func TestT3CodeFailedAnswerAsksAgainThenLeavesItToT3Code(t *testing.T) {
	f := newFakeT3Code(t)
	f.threads = t3codeQuestionThreads()[:1]
	f.questions["thr-1"] = []string{"req-full"}
	f.asked["req-full"] = t3codeFakeQuestions()
	f.refuseRespond = 2
	h := startBridgeHost(t, f, func(_ context.Context, _ proto.Interaction) proto.Resolution {
		return proto.Resolution{Answers: map[string]string{"Which folder should it scan?": "A new one"}}
	})
	waitFor(t, "the card asked again after the failed answer", func() bool { return len(h.askedCards()) == 2 })
	cards := h.askedCards()
	if cards[0].ID != t3codeAskID("thr-1", "req-full") || cards[1].ID == cards[0].ID || cards[1].SessionID != "t3code-thr-1" ||
		len(cards[1].Questions) != 2 {
		t.Fatalf("cards = %+v, want the question again on a card of a new id", cards)
	}
	waitFor(t, "the second answer tried", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.refuseRespond == 0
	})
	f.mu.Lock()
	seen := f.listCalls
	f.mu.Unlock()
	waitFor(t, "a few more refreshes", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.listCalls >= seen+5
	})
	if got := len(h.askedCards()); got != 2 {
		t.Fatalf("%d cards, want none after the second failed answer", got)
	}
	if s := h.sessions()["t3code-thr-1"]; s.Status != proto.StatusBlocked {
		t.Fatalf("thr-1 = %+v, want Needs you: its question is left to T3 Code", s)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.responds) != 0 || len(f.pairings) != 2 || len(f.full) != 0 {
		t.Fatalf("responds = %q, pairings = %q, sessions left = %d", f.responds, f.pairings, len(f.full))
	}
}

// A T3 Code that cannot sign in at full access (one without the sign-in for MCP clients) cannot take an answer in a
// thread above the bridge's ceiling: the question is left to T3 Code, and for a while so are the next ones there, which
// get no card nobody could answer. A thread at approval-required still gets its cards.
func TestT3CodeFullAccessSignInFailingLeavesQuestionsToT3Code(t *testing.T) {
	f := newFakeT3Code(t)
	f.threads = t3codeQuestionThreads()[:1]
	f.questions["thr-1"] = []string{"req-full"}
	f.asked["req-full"], f.asked["req-full-2"], f.asked["req-1"] = t3codeFakeQuestions(), t3codeFakeQuestions(), t3codeFakeQuestions()
	f.noPairing = true
	h := startBridgeHost(t, f, func(_ context.Context, _ proto.Interaction) proto.Resolution {
		return proto.Resolution{Answers: map[string]string{"Which folder should it scan?": "A new one"}}
	})
	waitFor(t, "the card", func() bool { return len(h.askedCards()) == 1 })
	waitFor(t, "the sign-in tried", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.clients) == 1
	})
	f.mu.Lock()
	seen := f.listCalls
	f.mu.Unlock()
	waitFor(t, "a few more refreshes", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.listCalls >= seen+3
	})
	f.mu.Lock()
	f.threads = t3codeQuestionThreads()
	f.questions["thr-1"] = []string{"req-full", "req-full-2"} // a new question in the full-access thread
	f.questions["thr-3"] = []string{"req-1"}                  // and one at approval-required
	f.mu.Unlock()
	waitFor(t, "the approval-required thread's answer", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.responds) == 1
	})
	f.mu.Lock()
	seen = f.listCalls
	f.mu.Unlock()
	waitFor(t, "a few more refreshes", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.listCalls >= seen+5
	})
	cards := h.askedCards()
	if len(cards) != 2 || cards[0].SessionID != "t3code-thr-1" || cards[1].SessionID != "t3code-thr-3" {
		t.Fatalf("cards = %+v, want thr-1's first question and thr-3's, no more", cards)
	}
	if s := h.sessions()["t3code-thr-1"]; s.Status != proto.StatusBlocked {
		t.Fatalf("thr-1 = %+v, want Needs you", s)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !slices.Equal(f.responds, []string{`thr-3 req-1 {"q1":"new"}`}) || len(f.fullCalls) != 0 || len(f.clients) != 1 {
		t.Fatalf("responds = %q, full-access calls = %q, sign-ins = %d: want one sign-in tried, thr-3 answered",
			f.responds, f.fullCalls, len(f.clients))
	}
}

// A question answered in T3 Code takes its card back from the phone; one handed back to the computer is left to T3
// Code and not asked again.
func TestT3CodeQuestionCardWithdrawnOrHandedBack(t *testing.T) {
	f := newFakeT3Code(t)
	f.threads = t3codeQuestionThreads()[1:]
	f.questions["thr-3"] = []string{"req-1"}
	f.asked["req-1"] = t3codeFakeQuestions()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	h := startBridgeHost(t, f, func(ctx context.Context, ix proto.Interaction) proto.Resolution {
		if ix.ID == t3codeAskID("thr-3", "req-1") {
			select {
			case <-release: // the card stays up
			case <-ctx.Done():
			}
		}
		return proto.Resolution{Dismiss: true}
	})
	waitFor(t, "the card", func() bool { return len(h.askedCards()) == 1 })

	f.mu.Lock()
	f.questions["thr-3"] = []string{"req-2"} // req-1 answered in T3 Code; the run asks again
	f.asked["req-2"] = t3codeFakeQuestions()
	f.mu.Unlock()
	id := t3codeAskID("thr-3", "req-1")
	waitFor(t, "the answered card taken back", func() bool {
		return slices.Contains(h.cancelIDs(), id)
	})
	waitFor(t, "the next question's card", func() bool { return len(h.askedCards()) == 2 })
	f.mu.Lock()
	seen := f.listCalls
	f.mu.Unlock()
	waitFor(t, "a few more refreshes", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.listCalls >= seen+5
	})
	if cards := h.askedCards(); len(cards) != 2 || cards[1].ID != t3codeAskID("thr-3", "req-2") {
		t.Fatalf("a card handed back was asked again: %+v", cards)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.responds) != 0 {
		t.Fatalf("answered in T3 Code for a card nobody answered: %q", f.responds)
	}
	if s := h.sessions()["t3code-thr-3"]; s.Status != proto.StatusBlocked {
		t.Fatalf("thr-3 = %+v, want Needs you while req-2 waits", s)
	}
}

// Busy T3 Code threads steer mid-turn when session.send carries steer: true (via MCP t3_thread_send with mode "steer"):
// a thread above approval-required signs in a temporary full-access session and revokes it after, an approval-required
// thread uses the bridge's own session, and a thread whose mode rose since the last list retries at full access.
// Sends without steer, and sends to idle threads, keep using `t3 thread send`.
func TestT3CodeSteerBusyThreadsAndModeCeiling(t *testing.T) {
	f := newFakeT3Code(t)
	f.threads = []map[string]any{
		{"threadId": "thr-agy", "projectId": "proj-1", "title": "Busy agy", "status": "running",
			"providerInstanceId": "antigravity", "model": "gemini-pro", "runtimeMode": "full-access",
			"interactionMode": "default", "itemCount": 3, "updatedAt": "2026-11-20T10:00:00.000Z"},
		{"threadId": "thr-appr", "projectId": "proj-1", "title": "Busy approval-required", "status": "running",
			"providerInstanceId": "codex", "model": "gpt-5", "runtimeMode": "approval-required",
			"interactionMode": "default", "itemCount": 2, "updatedAt": "2026-11-20T09:50:00.000Z"},
		{"threadId": "thr-idle", "projectId": "proj-1", "title": "Done thread", "status": "completed",
			"providerInstanceId": "antigravity", "model": "gemini-pro", "runtimeMode": "full-access",
			"interactionMode": "default", "itemCount": 4, "updatedAt": "2026-11-20T09:00:00.000Z"},
	}
	h := startBridgeHost(t, f, nil)
	waitFor(t, "all three threads listed", func() bool {
		m := h.sessions()
		return m["t3code-thr-agy"].Agent == agyAgent && m["t3code-thr-appr"].SessionID != "" && m["t3code-thr-idle"].Status == proto.StatusDone
	})

	send := func(sid, text, id string, steer bool) map[string]any {
		t.Helper()
		params := map[string]any{"session_id": sid, "text": text, "client_msg_id": id}
		if steer {
			params["steer"] = true
		}
		raw, err := h.call(t, "session.send", params)
		if err != nil {
			t.Fatalf("session.send(%s, steer=%v): %v", sid, steer, err)
		}
		var out map[string]any
		_ = json.Unmarshal(raw, &out)
		return out
	}

	// 1. Busy full-access Antigravity thread + steer: signs in full-access, steers via MCP, no queued, revokes session.
	if out := send("t3code-thr-agy", "change direction", "steer-1", true); out["ok"] != true || out["queued"] != nil {
		t.Fatalf("busy full-access steer = %v, want {ok:true} without queued", out)
	}
	f.mu.Lock()
	if !slices.Equal(f.mcpSends, []string{"full thr-agy steer change direction"}) || len(f.sends) != 0 {
		t.Errorf("after full-access steer: mcpSends=%q cli sends=%q", f.mcpSends, f.sends)
	}
	if len(f.pairings) != 1 || !strings.HasPrefix(f.pairings[0], "Persona steer ") || !slices.Contains(f.revoked, "sess-full-1") || len(f.full) != 0 {
		t.Errorf("after full-access steer: pairings=%q revoked=%q live=%d", f.pairings, f.revoked, len(f.full))
	}
	f.mu.Unlock()

	// 2. Busy approval-required thread + steer: uses bridge's own session without signing in full-access.
	if out := send("t3code-thr-appr", "check edge case", "steer-2", true); out["ok"] != true || out["queued"] != nil {
		t.Fatalf("busy approval-required steer = %v, want {ok:true} without queued", out)
	}
	f.mu.Lock()
	if len(f.mcpSends) != 2 || f.mcpSends[1] != "mcp thr-appr steer check edge case" || len(f.pairings) != 1 || len(f.sends) != 0 {
		t.Errorf("after approval-required steer: mcpSends=%q pairings=%q cli sends=%q", f.mcpSends, f.pairings, f.sends)
	}
	f.mu.Unlock()

	// 3. Mode upgraded in T3 Code since last list: bridge tries own session, gets runtime_mode_escalation_denied,
	// signs in temporary full-access session, succeeds, and revokes it.
	upgradedOnce := false
	f.mu.Lock()
	f.threadSendHandler = func(w http.ResponseWriter, id json.RawMessage, args map[string]any, fullAccess bool) bool {
		if args["threadId"] == "thr-appr" && !fullAccess {
			upgradedOnce = true
			writeT3Failure(w, id, "runtime_mode_escalation_denied", "Thread thr-appr now runs in full-access.")
			return true
		}
		return false
	}
	f.mu.Unlock()
	if out := send("t3code-thr-appr", "escalated steer", "steer-3", true); out["ok"] != true || out["queued"] != nil {
		t.Fatalf("upgraded-mode steer = %v, want {ok:true} without queued", out)
	}
	f.mu.Lock()
	f.threadSendHandler = nil
	if !upgradedOnce || len(f.mcpSends) != 3 || f.mcpSends[2] != "full thr-appr steer escalated steer" ||
		len(f.pairings) != 2 || !slices.Contains(f.revoked, "sess-full-2") || len(f.full) != 0 {
		t.Errorf("after upgraded-mode steer: upgradedOnce=%v mcpSends=%q pairings=%q revoked=%q live=%d",
			upgradedOnce, f.mcpSends, f.pairings, f.revoked, len(f.full))
	}
	f.mu.Unlock()

	// 4. Busy thread WITHOUT steer: unchanged CLI queue path, returns queued: true, no MCP send or sign-in.
	if out := send("t3code-thr-agy", "normal follow-up", "plain-1", false); out["ok"] != true || out["queued"] != true {
		t.Fatalf("busy non-steer send = %v, want {ok:true, queued:true}", out)
	}
	f.mu.Lock()
	if !slices.Equal(f.sends, []string{"thr-agy normal follow-up"}) || len(f.mcpSends) != 3 || len(f.pairings) != 2 {
		t.Errorf("after non-steer send: cli sends=%q mcpSends=%q pairings=%q", f.sends, f.mcpSends, f.pairings)
	}
	f.mu.Unlock()

	// 5. Idle thread WITH steer: skips MCP steer and full-access sign-in, uses CLI to start a new turn.
	if out := send("t3code-thr-idle", "start fresh turn", "idle-steer-1", true); out["ok"] != true || out["queued"] != nil {
		t.Fatalf("idle steer send = %v, want {ok:true} without queued", out)
	}
	f.mu.Lock()
	if len(f.sends) != 2 || f.sends[1] != "thr-idle start fresh turn" || len(f.mcpSends) != 3 || len(f.pairings) != 2 {
		t.Errorf("after idle steer send: cli sends=%q mcpSends=%q pairings=%q", f.sends, f.mcpSends, f.pairings)
	}
	f.mu.Unlock()

	// 6. T3 Code accepts t3_thread_send(mode: "steer") but itself queues it (e.g. slash command or non-steering
	// provider): returns queued: true and MUST NOT fall back to CLI.
	f.mu.Lock()
	f.threadSendHandler = func(w http.ResponseWriter, id json.RawMessage, args map[string]any, fullAccess bool) bool {
		writeT3Tool(w, id, map[string]any{"threadId": args["threadId"], "messageId": "msg-q", "runId": "run-q",
			"status": "queued", "delivery": "queued"})
		return true
	}
	f.mu.Unlock()
	if out := send("t3code-thr-agy", "/compact", "steer-queued-1", true); out["ok"] != true || out["queued"] != true {
		t.Fatalf("server-queued steer = %v, want {ok:true, queued:true}", out)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sends) != 2 || len(f.full) != 0 {
		t.Errorf("server-queued steer fell back to CLI or leaked session: cli sends=%q live=%d", f.sends, len(f.full))
	}
}

// Pre-dispatch refusals on t3_thread_send(mode: "steer") (older T3 Code rejecting mode, turn ended with no steerable
// run, or failed full-access sign-in) fall back cleanly to `t3 thread send` and report queued truthfully. Ambiguous
// failures (orchestration_error, HTTP 500, missing receipt) never fall back and report delivered: "unknown" so a
// message is never delivered twice; definite non-fallback refusals (thread_not_found, archived) fail cleanly without
// falling back or marking unknown.
func TestT3CodeSteerFallbacksAndDuplicateSafety(t *testing.T) {
	setup := func(t *testing.T) (*fakeT3Code, *bridgeHost) {
		t.Helper()
		f := newFakeT3Code(t)
		f.threads = []map[string]any{
			{"threadId": "thr-1", "projectId": "proj-1", "title": "Busy full-access", "status": "running",
				"providerInstanceId": "antigravity", "model": "gemini-pro", "runtimeMode": "full-access",
				"interactionMode": "default", "itemCount": 2, "updatedAt": "2026-11-20T10:00:00.000Z"},
		}
		h := startBridgeHost(t, f, nil)
		waitFor(t, "thr-1 listed", func() bool { return h.sessions()["t3code-thr-1"].Status == proto.StatusWorking })
		return f, h
	}

	fallbackCases := []struct {
		name       string
		noPairing  bool
		makeIdle   bool
		wantQueued bool
		handler    func(w http.ResponseWriter, id json.RawMessage, args map[string]any, fullAccess bool) bool
	}{
		{
			name:       "older server JSON-RPC -32602 invalid params",
			wantQueued: true,
			handler: func(w http.ResponseWriter, id json.RawMessage, _ map[string]any, _ bool) bool {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0", "id": id,
					"error": map[string]any{"code": -32602, "message": `Invalid params: unknown argument "mode"`},
				})
				return true
			},
		},
		{
			name:       "older server plain-text Unknown argument mode",
			wantQueued: true,
			handler: func(w http.ResponseWriter, id json.RawMessage, _ map[string]any, _ bool) bool {
				writeT3Result(w, id, map[string]any{
					"isError": true,
					"content": []map[string]any{{"type": "text", "text": `Unknown argument "mode". Accepted arguments: threadId, message.`}},
				})
				return true
			},
		},
		{
			name:       "older server invalid_request",
			wantQueued: true,
			handler: func(w http.ResponseWriter, id json.RawMessage, _ map[string]any, _ bool) bool {
				writeT3Failure(w, id, "invalid_request", "Unsupported mode steer.")
				return true
			},
		},
		{
			name:       "turn not yet steerable falls back and reports queued",
			wantQueued: true,
			handler: func(w http.ResponseWriter, id json.RawMessage, args map[string]any, _ bool) bool {
				writeT3Failure(w, id, "thread_not_sendable",
					fmt.Sprintf("Thread %s has no running turn that can be steered. Send with mode: \"auto\" or \"queue\" to start a new turn there.", args["threadId"]))
				return true
			},
		},
		{
			name:       "turn just ended falls back and starts without queued",
			makeIdle:   true,
			wantQueued: false,
			handler: func(w http.ResponseWriter, id json.RawMessage, args map[string]any, _ bool) bool {
				writeT3Failure(w, id, "thread_not_sendable",
					fmt.Sprintf("Thread %s has no running turn that can be steered. Send with mode: \"auto\" or \"queue\" to start a new turn there.", args["threadId"]))
				return true
			},
		},
		{
			name:       "full-access sign-in unavailable falls back to CLI queue",
			noPairing:  true,
			wantQueued: true,
		},
	}

	for i, tc := range fallbackCases {
		t.Run(tc.name, func(t *testing.T) {
			f, h := setup(t)
			f.mu.Lock()
			f.noPairing = tc.noPairing
			if tc.handler != nil {
				hFn := tc.handler
				makeIdle := tc.makeIdle
				f.threadSendHandler = func(w http.ResponseWriter, id json.RawMessage, args map[string]any, fullAccess bool) bool {
					if makeIdle {
						f.mu.Lock()
						f.threads[0]["status"] = "completed"
						f.mu.Unlock()
					}
					return hFn(w, id, args, fullAccess)
				}
			}
			f.mu.Unlock()

			raw, err := h.call(t, "session.send", map[string]any{
				"session_id": "t3code-thr-1", "text": "fallback msg", "steer": true,
				"client_msg_id": fmt.Sprintf("fb-%d", i),
			})
			if err != nil {
				t.Fatalf("session.send: %v", err)
			}
			var out map[string]any
			_ = json.Unmarshal(raw, &out)
			gotQueued := out["queued"] == true
			if out["ok"] != true || gotQueued != tc.wantQueued {
				t.Fatalf("reply = %v, want ok=true queued=%v", out, tc.wantQueued)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if !slices.Equal(f.sends, []string{"thr-1 fallback msg"}) {
				t.Errorf("cli sends = %q, want one fallback send", f.sends)
			}
			if len(f.full) != 0 {
				t.Errorf("full-access sessions left = %d, want 0", len(f.full))
			}
		})
	}

	uncertainCases := []struct {
		name    string
		handler func(w http.ResponseWriter, id json.RawMessage, args map[string]any, fullAccess bool) bool
	}{
		{
			name: "orchestration_error is uncertain and never falls back",
			handler: func(w http.ResponseWriter, id json.RawMessage, _ map[string]any, _ bool) bool {
				writeT3Failure(w, id, "orchestration_error", "Unable to send to thread thr-1: durable projection timed out")
				return true
			},
		},
		{
			name: "HTTP 500 is uncertain and never falls back",
			handler: func(w http.ResponseWriter, _ json.RawMessage, _ map[string]any, _ bool) bool {
				w.WriteHeader(http.StatusInternalServerError)
				return true
			},
		},
		{
			name: "empty delivery receipt is uncertain and never falls back",
			handler: func(w http.ResponseWriter, id json.RawMessage, _ map[string]any, _ bool) bool {
				writeT3Tool(w, id, map[string]any{"threadId": "thr-1"})
				return true
			},
		},
	}

	for i, tc := range uncertainCases {
		t.Run(tc.name, func(t *testing.T) {
			f, h := setup(t)
			f.mu.Lock()
			f.threadSendHandler = tc.handler
			f.mu.Unlock()

			_, err := h.call(t, "session.send", map[string]any{
				"session_id": "t3code-thr-1", "text": "do not duplicate", "steer": true,
				"client_msg_id": fmt.Sprintf("unc-%d", i),
			})
			if err == nil || !sessionexec.MaybeDelivered(err) {
				t.Fatalf("err = %v, want delivered: unknown (maybeDelivered)", err)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.sends) != 0 {
				t.Errorf("uncertain steer fell back to CLI and risked duplicate delivery: sends=%q", f.sends)
			}
			if len(f.full) != 0 {
				t.Errorf("full-access sessions left = %d, want 0", len(f.full))
			}
		})
	}

	definiteCases := []struct{ name, code, message string }{
		{name: "archived thread does not fall back or mark unknown", code: "thread_not_sendable", message: "Thread thr-1 is archived and cannot receive messages."},
		{name: "missing thread does not fall back or mark unknown", code: "thread_not_found", message: "The thread was not found."},
	}
	for i, tc := range definiteCases {
		t.Run(tc.name, func(t *testing.T) {
			f, h := setup(t)
			f.mu.Lock()
			code, msg := tc.code, tc.message
			f.threadSendHandler = func(w http.ResponseWriter, id json.RawMessage, _ map[string]any, _ bool) bool {
				writeT3Failure(w, id, code, msg)
				return true
			}
			f.mu.Unlock()

			_, err := h.call(t, "session.send", map[string]any{
				"session_id": "t3code-thr-1", "text": "refused msg", "steer": true,
				"client_msg_id": fmt.Sprintf("def-%d", i),
			})
			var re *rpc.Error // a definite refusal says nothing was delivered, in T3 Code's code and words (#35240)
			if !errors.As(err, &re) || re.Code != code || sessionexec.DeliveredOf(re) != "none" || !strings.Contains(re.Message, msg) {
				t.Fatalf("err = %v, want a definite refusal: code %q, delivered none, message containing %q", err, code, msg)
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			if len(f.sends) != 0 || len(f.full) != 0 {
				t.Errorf("definite refusal: cli sends=%q live=%d", f.sends, len(f.full))
			}
		})
	}
}

// A steer message with pictures stays on T3 Code's attachment path (t3_thread_send_attachments, which takes no mode
// and hardcodes mode "auto" server-side), reporting queued from its returned status.
func TestT3CodeSteerWithPicturesUsesAttachmentPath(t *testing.T) {
	f := newFakeT3Code(t)
	h := startBridgeHost(t, f, nil)
	waitFor(t, "thr-1 listed", func() bool { return h.sessions()["t3code-thr-1"].Status == proto.StatusWorking })

	png := base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nred"))
	sendPic := func(id, status string) map[string]any {
		t.Helper()
		f.mu.Lock()
		f.pictureStatus = status
		f.mu.Unlock()
		raw, err := h.call(t, "session.send", map[string]any{
			"session_id": "t3code-thr-1", "text": "look at this", "steer": true, "client_msg_id": id,
			"images": []any{map[string]any{"mime": "image/png", "data": png}},
		})
		if err != nil {
			t.Fatalf("picture steer (%s): %v", status, err)
		}
		var out map[string]any
		_ = json.Unmarshal(raw, &out)
		return out
	}

	if out := sendPic("pic-steer-1", "running"); out["ok"] != true || out["queued"] != nil {
		t.Fatalf("steered picture reply = %v, want {ok:true} without queued", out)
	}
	if out := sendPic("pic-steer-2", "queued"); out["ok"] != true || out["queued"] != true {
		t.Fatalf("queued picture reply = %v, want {ok:true, queued:true}", out)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.pictured) != 2 || len(f.mcpSends) != 0 || len(f.sends) != 0 || len(f.full) != 0 {
		t.Errorf("pictured=%q mcpSends=%q cli sends=%q live=%d", f.pictured, f.mcpSends, f.sends, len(f.full))
	}
}
