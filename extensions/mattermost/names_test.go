package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// IDs in Mattermost's form: 26 lower-case letters and digits.
const (
	meID    = "me00000000000000000000000a"
	aliceID = "alice00000000000000000000b"
	bobID   = "bob0000000000000000000000c"
	goneID  = "gone000000000000000000000d"
)

// directFake answers in the API's own JSON. A direct channel has an empty display_name and the two members' IDs as
// its name, in either order.
type directFake struct {
	srv    *httptest.Server
	mu     sync.Mutex
	hits   map[string]int
	meDown bool // /users/me answers 500
	stall  bool // user lookups hang until the caller gives up
}

func (f *directFake) set(change func(*directFake)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f)
}

func newDirectFake(t *testing.T) *directFake {
	t.Helper()
	f := &directFake{hits: map[string]int{}}
	channels := `[` +
		`{"id":"ch-town","team_id":"team-1","type":"O","display_name":"Town Square","name":"town-square","delete_at":0},` +
		`{"id":"ch-ops","team_id":"team-1","type":"P","display_name":"Ops","name":"ops","delete_at":0},` +
		`{"id":"ch-alice","team_id":"","type":"D","display_name":"","name":"` + aliceID + `__` + meID + `","delete_at":0},` +
		`{"id":"ch-bob","team_id":"","type":"D","display_name":"","name":"` + meID + `__` + bobID + `","delete_at":0},` +
		`{"id":"ch-self","team_id":"","type":"D","display_name":"","name":"` + meID + `__` + meID + `","delete_at":0},` +
		`{"id":"ch-gone","team_id":"","type":"D","display_name":"","name":"` + goneID + `__` + meID + `","delete_at":0},` +
		`{"id":"ch-group","team_id":"","type":"G","display_name":"alice, bob","name":"5f1c","delete_at":0}` +
		`]`
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/api/v4")
		f.mu.Lock()
		f.hits[path]++
		down, stall := f.meDown, f.stall
		f.mu.Unlock()
		if stall && strings.HasPrefix(path, "/users/") && !strings.HasPrefix(path, "/users/me/") {
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case path == "/users/me":
			if down {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			fmt.Fprintf(w, `{"id":%q,"username":"reader","nickname":""}`, meID)
		case path == "/users/"+aliceID:
			fmt.Fprintf(w, `{"id":%q,"username":"alice","nickname":"Alice Example"}`, aliceID)
		case path == "/users/"+bobID:
			fmt.Fprintf(w, `{"id":%q,"username":"bob","nickname":""}`, bobID)
		case path == "/users/"+meID:
			fmt.Fprintf(w, `{"id":%q,"username":"reader","nickname":""}`, meID)
		case path == "/users/me/teams":
			fmt.Fprint(w, `[{"id":"team-1","display_name":"Example Team"}]`)
		case path == "/users/me/teams/team-1/channels":
			fmt.Fprint(w, channels)
		case strings.HasSuffix(path, "/unread"):
			id := strings.TrimSuffix(strings.TrimPrefix(path, "/users/me/channels/"), "/unread")
			fmt.Fprintf(w, `{"team_id":"team-1","channel_id":%q,"msg_count":2,"mention_count":1}`, id)
		case path == "/channels/ch-alice/posts":
			fmt.Fprintf(w, `{"order":["post-1"],"posts":{"post-1":{"id":"post-1","create_at":%d,"user_id":%q,"channel_id":"ch-alice","message":"Lunch?"}},"prev_post_id":""}`,
				time.Date(2026, 11, 10, 16, 30, 0, 0, time.UTC).UnixMilli(), aliceID)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *directFake) app() *app {
	return &app{client: newClient(f.srv.URL, testToken), timezone: "Asia/Shanghai"}
}

func (f *directFake) count(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits[path]
}

// rowsByKey is each row's title and subtitle by channel.
func rowsByKey(v *wire.View) map[string][2]string {
	out := map[string][2]string{}
	for _, item := range v.Sections[0].Items {
		out[strings.TrimPrefix(item.Key, "channel-")] = [2]string{item.Title, item.Subtitle}
	}
	return out
}

func TestDirectMessagesAreNamedByTheOtherPerson(t *testing.T) {
	f := newDirectFake(t)
	a := f.app()
	r := &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}

	inbox, err := a.page(t.Context(), r, pageState{})
	if err != nil {
		t.Fatal(err)
	}
	if err := wire.CheckView(inbox); err != nil {
		t.Fatal(err)
	}
	rows := rowsByKey(inbox)
	for id, want := range map[string]string{
		"ch-town":  "Town Square",
		"ch-alice": "Alice Example (alice)", // the reader's ID is second in the name
		"ch-bob":   "bob",                   // the reader's ID is first
		"ch-self":  "reader",                // a note to oneself
		"ch-gone":  "Direct message",        // the other account no longer exists
		"ch-group": "alice, bob",
	} {
		if rows[id][0] != want {
			t.Errorf("unread row %s is titled %q, want %q", id, rows[id][0], want)
		}
	}
	for id, row := range rows {
		if strings.Contains(row[0], "__") {
			t.Errorf("unread row %s still shows the pair of IDs: %q", id, row[0])
		}
	}
	if n := f.count("/users/me"); n != 1 {
		t.Errorf("asked who the reader is %d times in one view, want 1", n)
	}
	if n := f.count("/users/" + aliceID); n != 1 {
		t.Errorf("looked alice up %d times in one view, want 1", n)
	}
}

func TestChannelListSaysEachTypeInTheViewersLanguage(t *testing.T) {
	a := newDirectFake(t).app()
	for locale, want := range map[string]map[string]string{
		"en":      {"ch-town": "Public channel", "ch-ops": "Private channel", "ch-alice": "Direct message", "ch-group": "Group message"},
		"ja":      {"ch-town": "公開チャンネル", "ch-ops": "非公開チャンネル", "ch-alice": "ダイレクトメッセージ", "ch-group": "グループメッセージ"},
		"zh-Hans": {"ch-town": "公开频道", "ch-ops": "私有频道", "ch-alice": "私信", "ch-group": "群聊"},
	} {
		v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}, pageState{Mode: "channels", TeamID: "team-1"})
		if err != nil {
			t.Fatal(err)
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatal(err)
		}
		rows := rowsByKey(v)
		for id, kind := range want {
			if rows[id][1] != kind {
				t.Errorf("%s: channel %s is subtitled %q, want %q", locale, id, rows[id][1], kind)
			}
		}
		if rows["ch-alice"][0] != "Alice Example (alice)" {
			t.Errorf("%s: the direct channel is titled %q", locale, rows["ch-alice"][0])
		}
	}
	if got := textsFor("en").kind("X"); got != "X" {
		t.Errorf("an unknown type reads %q, want it as Mattermost sent it", got)
	}
}

// A failed lookup costs the name, never the list.
func TestDirectMessageNamesFallBackWhenTheReaderCannotBeRead(t *testing.T) {
	f := newDirectFake(t)
	f.set(func(f *directFake) { f.meDown = true })
	a := f.app()
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "zh-Hans", UIVersion: 6}}, pageState{Mode: "channels", TeamID: "team-1"})
	if err != nil {
		t.Fatalf("the channel list failed with the reader lookup: %v", err)
	}
	rows := rowsByKey(v)
	if rows["ch-alice"][0] != "私信" || rows["ch-town"][0] != "Town Square" {
		t.Errorf("rows %v", rows)
	}
	if n := f.count("/users/me"); n != 1 {
		t.Errorf("asked who the reader is %d times after it failed, want 1", n)
	}
}

// The names are an extra on a list that is already fetched: a profile endpoint that hangs costs the view its name
// budget once, not a timeout.
func TestSlowNameLookupsDoNotHoldTheListPastTheirBudget(t *testing.T) {
	old := nameBudget
	nameBudget = 150 * time.Millisecond
	t.Cleanup(func() { nameBudget = old })
	f := newDirectFake(t)
	f.set(func(f *directFake) { f.stall = true })
	a := f.app()
	start := time.Now()
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "channels", TeamID: "team-1"})
	if err != nil {
		t.Fatalf("the channel list failed with the name lookups: %v", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("the list took %s with four direct channels and a hanging profile endpoint", took)
	}
	rows := rowsByKey(v)
	for _, id := range []string{"ch-alice", "ch-bob", "ch-self", "ch-gone"} {
		if rows[id][0] != "Direct message" {
			t.Errorf("row %s is titled %q", id, rows[id][0])
		}
	}
	if rows["ch-town"][0] != "Town Square" {
		t.Errorf("rows %v", rows)
	}
	if n := f.count("/users/me"); n != 1 {
		t.Errorf("asked who the reader is %d times, want once and then no more lookups", n)
	}
}

func TestToolsNameDirectMessagesAndSayTypesAndTimesInWords(t *testing.T) {
	a := newDirectFake(t).app()
	unread, err := a.callTool(t.Context(), "mattermost_unread", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"- Channel ch-alice (team ): Alice Example (alice) | direct message (D) | unread: 2 | mentions: 1",
		"- Channel ch-town (team team-1): Town Square | public channel (O) | unread: 2 | mentions: 1",
	} {
		if !strings.Contains(unread, want) {
			t.Errorf("mattermost_unread is missing %q:\n%s", want, unread)
		}
	}
	channels, err := a.callTool(t.Context(), "mattermost_channels", json.RawMessage(`{"team_id":"team-1"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"- Channel ch-bob: bob | type: direct message (D)", "- Channel ch-ops: Ops | type: private channel (P)", "- Channel ch-group: alice, bob | type: group message (G)"} {
		if !strings.Contains(channels, want) {
			t.Errorf("mattermost_channels is missing %q:\n%s", want, channels)
		}
	}
	if strings.Contains(unread+channels, "__") {
		t.Errorf("a tool still prints a pair of IDs:\n%s\n%s", unread, channels)
	}
	posts, err := a.callTool(t.Context(), "mattermost_posts", json.RawMessage(`{"channel_id":"ch-alice"}`))
	if err != nil || !strings.Contains(posts, "- Post post-1 at 2026-11-11T00:30:00+08:00 by Alice Example (alice):") {
		t.Fatalf("%v %s", err, posts)
	}
}

// zoneHub is a hub whose time zone setting can change while the extension runs.
type zoneHub struct {
	zone string
	err  error
}

func (h *zoneHub) RuntimeInfo(context.Context) (wire.HubInfo, error) {
	return wire.HubInfo{Timezone: h.zone}, h.err
}

func TestPostTimesFollowTheHubsCurrentZone(t *testing.T) {
	a := newDirectFake(t).app()
	hub := &zoneHub{zone: "UTC"}
	a.hub = hub
	read := func() string {
		t.Helper()
		text, err := a.callTool(t.Context(), "mattermost_posts", json.RawMessage(`{"channel_id":"ch-alice"}`))
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	if text := read(); !strings.Contains(text, "at 2026-11-10T16:30:00Z by") {
		t.Errorf("with the hub in UTC:\n%s", text)
	}
	hub.zone = "America/Los_Angeles"
	if text := read(); !strings.Contains(text, "at 2026-11-10T08:30:00-08:00 by") {
		t.Errorf("after the hub moved to Los Angeles:\n%s", text)
	}
	hub.err = errors.New("hub is away")
	if text := read(); !strings.Contains(text, "at 2026-11-11T00:30:00+08:00 by") {
		t.Errorf("with the hub unreachable the zone given at start is used:\n%s", text)
	}
	at := time.Date(2026, 11, 10, 16, 30, 0, 0, time.UTC)
	if got := stamp(at.UnixMilli(), "No/Such_Zone"); got != at.In(time.Local).Format(time.RFC3339) {
		t.Errorf("an unknown zone reads %q, want local time", got)
	}
	if got := stamp(0, "UTC"); got != "unknown time" {
		t.Errorf("a post without a time reads %q", got)
	}
}

// stalledHub never answers; it only gives up with its caller.
type stalledHub struct{}

func (stalledHub) RuntimeInfo(ctx context.Context) (wire.HubInfo, error) {
	<-ctx.Done()
	return wire.HubInfo{}, ctx.Err()
}

// A hub that does not name the zone costs the posts tool its zone budget, not the posts it has already read.
func TestAStalledHubDoesNotFailThePostsTool(t *testing.T) {
	old := zoneBudget
	zoneBudget = 50 * time.Millisecond
	t.Cleanup(func() { zoneBudget = old })
	a := newDirectFake(t).app()
	a.hub = stalledHub{}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	text, err := a.callTool(ctx, "mattermost_posts", json.RawMessage(`{"channel_id":"ch-alice"}`))
	if err != nil {
		t.Fatalf("the posts failed with the hub's zone: %v", err)
	}
	if !strings.Contains(text, "at 2026-11-11T00:30:00+08:00 by Alice Example (alice)") {
		t.Errorf("want the zone given at start:\n%s", text)
	}
}
