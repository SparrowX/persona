// A workspace that got another name at its computer, with a whole hub: its own database, a manager on the bus and an app.
// An update is the case that counts most: the hub restarts first, then the computer's node, updated as well, lists the
// new names.
package upgradetest_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/hub/updateprogram/upgradetest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

const spaceNamesManager = "jb_space_names_manager_token_001"

// spaceNamesHub is a hub with computer studio, the manager that lists its sessions, and an app of the owner's.
type spaceNamesHub struct {
	t         *testing.T
	home, dsn string
	url       string
	stop      func()
	manager   *rpc.Peer

	mu     sync.Mutex
	told   []string // what the manager was told: "bot-2→Research" for a rename, "resync", "mutes studio/Research"
	events []string // the pins and mutes events the app got
}

func newSpaceNamesHub(t *testing.T) *spaceNamesHub {
	t.Helper()
	base := os.Getenv("PERSONA_TEST_DATABASE_URL")
	if base == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	dsn, _ := upgradetest.Database(t, base, db.HubSet)
	seedHandoverHubIdentity(t, dsn, spaceNamesManager)
	f := &spaceNamesHub{t: t, home: t.TempDir(), dsn: dsn}
	f.start()
	return f
}

// start starts the hub, on the same database each time, and connects the manager, with studio on, and the app.
func (f *spaceNamesHub) start() {
	f.t.Helper()
	f.url, f.stop = startTestHubProcess(f.t, f.home, upgradetest.Address(f.t), f.dsn, "studio")
	ctx, cancel := context.WithCancel(f.t.Context())
	f.t.Cleanup(cancel)
	ws, err := bus.Dial(ctx, f.url, spaceNamesManager, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	conn := bus.NewConn(ctx, ws)
	f.manager = rpc.New("manager", conn)
	f.manager.OnEvent = f.event
	f.manager.OnRequest = func(_ context.Context, _ string, params json.RawMessage) (any, error) {
		var call struct {
			Method string `json:"method"`
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		if json.Unmarshal(params, &call) == nil && call.Method == "space.rename" {
			return map[string]string{"name": call.Params.Name + "!"}, nil // the name the workspace shows is the host's to say
		}
		return map[string]any{}, nil
	}
	go func() { _ = f.manager.Serve(ctx, conn) }()
	hello, done := context.WithTimeout(ctx, 10*time.Second)
	defer done()
	if err := f.manager.Call(hello, assistantwire.MethodHello, map[string]any{"id": assistantwire.AssistantID}, nil); err != nil {
		f.t.Fatal(err)
	}
	f.report(true)
	app, _, err := websocket.Dial(ctx, strings.Replace(f.url, "http", "ws", 1)+"/api/v1/ws", &websocket.DialOptions{HTTPHeader: ownerHeaders()})
	if err != nil {
		f.t.Fatal(err)
	}
	app.SetReadLimit(4 << 20)
	if _, _, err := app.Read(ctx); err != nil { // its hello: from here on it gets every event
		f.t.Fatal(err)
	}
	go func() {
		for {
			_, raw, err := app.Read(ctx)
			if err != nil {
				return
			}
			var e struct{ Type string }
			if json.Unmarshal(raw, &e) == nil && (e.Type == "pins" || e.Type == "mutes") {
				f.mu.Lock()
				f.events = append(f.events, e.Type)
				f.mu.Unlock()
			}
		}
	}()
}

func ownerHeaders() http.Header {
	return http.Header{"Authorization": {"Bearer owner-test-token"}, "X-Persona-Client": {"cli/dev"}, "Content-Type": {"application/json"},
		"X-Persona-Client-Protocol": {strconv.Itoa(max(2, proto.MinClientProtocol))}, "X-Persona-Min-Hub-Protocol": {"1"},
		"X-Persona-App-Build": {strconv.Itoa(max(1, proto.MinAppBuild))}}
}

func (f *spaceNamesHub) event(event string, params json.RawMessage) {
	said := ""
	switch event {
	case assistantwire.EventTodoSpaceRenamed:
		var r assistantwire.TodoSpaceRenamed
		_ = json.Unmarshal(params, &r)
		said = r.Old + "→" + r.New
		if r.MachineID != "studio" {
			said += " on " + r.MachineID
		}
	case assistantwire.EventFleetSessionsResync:
		said = "resync"
	case assistantwire.EventMutes:
		var m assistantwire.FleetMutes
		_ = json.Unmarshal(params, &m)
		if m.Mutes != nil {
			said = "mutes " + strings.Join(m.Mutes.Spaces, ",")
		}
	}
	if said != "" {
		f.mu.Lock()
		f.told = append(f.told, said)
		f.mu.Unlock()
	}
}

// heard is how often the manager was told said, and the app's events, since the last forget.
func (f *spaceNamesHub) heard(said string) (n int, events string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.told {
		if s == said {
			n++
		}
	}
	return n, strings.Join(f.events, " ")
}

func (f *spaceNamesHub) forget() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.told, f.events = nil, nil
}

func (f *spaceNamesHub) eventually(what string, ok func() bool) {
	f.t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for deadline := time.After(20 * time.Second); !ok(); {
		select {
		case <-tick.C:
		case <-deadline:
			f.mu.Lock()
			defer f.mu.Unlock()
			f.t.Fatalf("not in time: %s (the manager was told %q, the app %q)", what, f.told, f.events)
		}
	}
}

func (f *spaceNamesHub) tell(event string, params any) {
	f.t.Helper()
	if err := f.manager.Notify(event, params); err != nil {
		f.t.Fatal(err)
	}
}

// report has the manager say whether studio is on.
func (f *spaceNamesHub) report(on bool) {
	f.t.Helper()
	f.tell(devicewire.EventState, devicewire.States{Machines: []devicewire.State{{Connected: on, ConnectedAt: time.Now().UTC(),
		Machine: proto.Machine{ID: "studio", Name: "studio", Online: on}}}})
}

func (f *spaceNamesHub) list(rows []proto.Session) {
	f.t.Helper()
	f.tell(assistantwire.EventFleetSessions, assistantwire.FleetSessions{MachineID: "studio", Sessions: rows})
}

// patch is the first change to the list the manager told on this connection, or thinks it told.
func (f *spaceNamesHub) patch(rows []proto.Session) {
	f.t.Helper()
	base := 0
	p := assistantwire.FleetSessionsPatch{MachineID: "studio", Base: &base, Rows: map[wireids.SessionID]assistantwire.FleetSessionRow{}}
	for _, row := range rows {
		raw, err := json.Marshal(row)
		if err != nil {
			f.t.Fatal(err)
		}
		p.Rows[wireids.SessionID(row.SessionID)] = assistantwire.FleetSessionRow(raw)
	}
	f.tell(assistantwire.EventFleetSessionsPatch, p)
}

func (f *spaceNamesHub) do(method, path, body string) string {
	f.t.Helper()
	req, err := http.NewRequestWithContext(f.t.Context(), method, f.url+path, strings.NewReader(body))
	if err != nil {
		f.t.Fatal(err)
	}
	req.Header = ownerHeaders()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		f.t.Fatalf("%s %s: %d %s %v", method, path, resp.StatusCode, raw, err)
	}
	return strings.TrimSpace(string(raw))
}

// chosen is what is pinned and muted, of a workspace called name beside the one called notes.
func (f *spaceNamesHub) chosen(name string) bool {
	return f.do("GET", "/api/v1/pins", "") == fmt.Sprintf(`{"spaces":["studio/%s","studio/notes"],"sessions":["studio/bot-2"]}`, name) &&
		f.do("GET", "/api/v1/mutes", "") == fmt.Sprintf(`{"spaces":["studio/%s"],"sessions":[],"allowed":["studio/chat-1"]}`, name)
}

// choose pins and mutes the workspace called name, and has one of its chats notify all the same.
func (f *spaceNamesHub) choose(name string) {
	f.t.Helper()
	f.do("PUT", "/api/v1/pins", fmt.Sprintf(`{"spaces":["studio/%s","studio/notes"],"sessions":["studio/bot-2"]}`, name))
	f.do("PUT", "/api/v1/mutes", fmt.Sprintf(`{"spaces":["studio/%s"],"sessions":[],"allowed":["studio/chat-1"]}`, name))
	f.eventually("the app hears of what was chosen", func() bool { _, events := f.heard(""); return events == "pins mutes" })
	f.forget()
}

// spaceNamesRows is studio's list with its bot's workspace called name: two chats in it, the second in another app, one in
// another workspace and one in none.
func spaceNamesRows(name string) []proto.Session {
	row := func(id, kind, space, name string) proto.Session {
		return proto.Session{MachineID: "studio", SessionID: id, Agent: "claude", Cwd: "/home/example/work", SpaceKind: kind, SpaceID: space, SpaceName: name}
	}
	return []proto.Session{row("chat-1", "orca", "folder:w1", name), row("other", "orca", "folder:w2", "notes"), row("chat-2", "codex_app", "folder:w1", name), row("loose", "", "", "")}
}

// Renamed at the computer, a workspace keeps its pin, its mute, the chat turned back on in it and its to-dos, and everybody hears of it
// once, as after a rename in Persona. That one is done when it is answered, and the list that follows it changes nothing more.
func TestAWorkspaceRenamedAtItsComputerKeepsWhatPeopleChose(t *testing.T) {
	f := newSpaceNamesHub(t)
	f.list(spaceNamesRows("bot-2"))
	f.choose("bot-2")

	f.list(spaceNamesRows("Research"))
	f.eventually("they follow the new name", func() bool { return f.chosen("Research") })
	f.eventually("everybody hears of it", func() bool {
		renamed, events := f.heard("bot-2→Research")
		mutes, _ := f.heard("mutes studio/Research")
		return renamed == 1 && mutes == 1 && events == "pins mutes"
	})
	f.forget()

	if body := f.do("POST", "/api/v1/machines/studio/spaces/folder:w1/rename", `{"name":"Reviews"}`); body != `{"name":"Reviews!","ok":true}` {
		t.Fatalf("rename in Persona: %s", body)
	}
	if !f.chosen("Reviews!") {
		t.Fatalf("after the rename was answered: pins %s, mutes %s", f.do("GET", "/api/v1/pins", ""), f.do("GET", "/api/v1/mutes", ""))
	}
	f.list(spaceNamesRows("Reviews!"))
	f.eventually("the list comes", func() bool { n, _ := f.heard("Research→Reviews!"); return n == 2 })
	if _, events := f.heard(""); events != "pins mutes" || !f.chosen("Reviews!") {
		t.Fatalf("the app heard %q, want one event each", events)
	}
}

// The hub is updated, and the computer's workspace has another name in the first list that shows it afterwards, whatever comes before
// that list and whatever the stopped hub left.
func TestAWorkspaceRenamedWhileTheHubWasUpdated(t *testing.T) {
	f := newSpaceNamesHub(t)
	names := []string{"bot-2", "Research"}
	old, now := func() string { return names[len(names)-2] }, func() string { return names[len(names)-1] }
	f.list(spaceNamesRows(old()))
	f.choose(old())
	for _, c := range []struct {
		name   string
		before func()                      // while the hub still runs
		record func(record map[string]any) // what the stopped hub left (hub.devices_warm)
		lists  func()
	}{
		{name: "the whole list", lists: func() { f.list(spaceNamesRows(now())) }},
		{name: "a change to a list this hub does not have", lists: func() {
			f.patch(spaceNamesRows(now()))
			f.eventually("the hub asks for the whole list", func() bool { n, _ := f.heard("resync"); return n == 1 })
			f.list(spaceNamesRows(now()))
		}},
		{name: "lists without the workspace, as its host has not answered yet", lists: func() {
			f.list(nil)
			f.list(spaceNamesRows("")[1:2])
			f.list(spaceNamesRows(now()))
		}},
		{name: "the list as it was, then the change", lists: func() {
			f.list(spaceNamesRows(old()))
			f.patch(spaceNamesRows(now()))
		}},
		{name: "the computer was away when the hub stopped", before: func() {
			f.report(false)
			f.eventually("it is offline", func() bool { return strings.Contains(f.do("GET", "/api/v1/machines", ""), `"online":false`) })
		}, record: func(record map[string]any) {
			if machines := record["machines"].(map[string]any); len(machines) != 0 {
				t.Fatalf("the hub left the sessions of a computer that is away: %v", machines)
			}
		}, lists: func() { f.list(spaceNamesRows(now())) }},
		{name: "an older hub ran, an hour ago", record: func(record map[string]any) {
			delete(record, "spaces")
			record["saved_at"] = time.Now().Add(-time.Hour)
		}, lists: func() { f.list(spaceNamesRows(now())) }},
	} {
		t.Logf("%s: %s is called %s", c.name, old(), now())
		if c.before != nil {
			c.before()
		}
		f.stop()
		f.leave(c.record)
		f.forget()
		f.start()
		c.lists()
		f.eventually("they follow the new name", func() bool { return f.chosen(now()) })
		f.eventually("the to-dos and the app too", func() bool {
			n, events := f.heard(old() + "→" + now())
			return n == 1 && events == "pins mutes"
		})
		names = append(names, fmt.Sprintf("Research %d", len(names)))
	}
}

// leave changes the record the stopped hub left for the next one.
func (f *spaceNamesHub) leave(change func(map[string]any)) {
	f.t.Helper()
	store, err := db.Open(f.t.Context(), f.dsn, db.HubSet)
	if err != nil {
		f.t.Fatal(err)
	}
	defer store.Close()
	var record map[string]any
	if ok, err := store.Setting(f.t.Context(), "hub.devices_warm", &record); err != nil || !ok {
		f.t.Fatalf("the stopped hub left nothing: %v %v", ok, err)
	}
	if record["spaces"] == nil {
		f.t.Fatalf("the stopped hub left no workspaces: %v", record)
	}
	if change != nil {
		change(record)
		if err := store.PutSetting(f.t.Context(), "hub.devices_warm", record); err != nil {
			f.t.Fatal(err)
		}
	}
}
