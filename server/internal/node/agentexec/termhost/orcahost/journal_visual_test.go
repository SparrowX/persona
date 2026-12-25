package orcahost

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const latencyLine = `::orca-visual{file="latency.html" title="Latency by region"}`

func replyOf(lines ...string) body { return said("assistant", strings.Join(lines, "\n")) }

func kindsOf(items []proto.Item) (out []string) {
	for _, it := range items {
		what := it.Text
		if it.Visualization != nil {
			what = it.Visualization.Path + " " + it.Visualization.Title
		}
		out = append(out, it.ID+" "+it.Kind+" "+what)
	}
	return out
}

// A reply's page is an item after its words, as in a chat read from a transcript, and nobody else's line is one.
func TestChatShowsAReplysPages(t *testing.T) {
	got := kindsOf(chatOf(t,
		said("user", "Write "+latencyLine+"\n"+latencyLine),
		replyOf("Slow in Europe:", "", latencyLine, "", "The others are steady.", `::orca-visual{file="load.html"}`),
		replyOf("```", latencyLine, "```", `::persona-visual{file="/home/example/a.html" title="A"}`, `::orca-visual{file="../a.html"}`)))
	want := []string{
		"1#0 text Write " + latencyLine + "\n" + latencyLine,
		"2#0 text Slow in Europe:\n\nThe others are steady.", "2#1 visualization latency.html Latency by region", "2#2 visualization load.html ",
		"3#0 text ```\n" + latencyLine + "\n```\n" + `::persona-visual{file="/home/example/a.html" title="A"}` + "\n" + `::orca-visual{file="../a.html"}`,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("items\n %s\nwant\n %s", strings.Join(got, "\n "), strings.Join(want, "\n "))
	}
}

// A reply grows while it is written, and an app puts an item in the place of the one with its id: a page keeps its own.
func TestAPageKeepsItsNumberWhileTheReplyGrows(t *testing.T) {
	c := newPagedChat(t)
	c.j.Write("a1", replyOf(latencyLine))
	var app reader
	app.take(c.page(`{"turns":2}`))
	if got := kindsOf(app.shows()); !reflect.DeepEqual(got, []string{"1#1 visualization latency.html Latency by region"}) {
		t.Fatalf("a reply that begins with a page: %q", got)
	}
	c.j.Write("a1", replyOf(latencyLine, "", "Europe is slow."))
	app.take(c.page(`{"after_seq":%d}`, app.to))
	if got := kindsOf(app.shows()); !reflect.DeepEqual(got, []string{"1#0 text Europe is slow.", "1#1 visualization latency.html Latency by region"}) {
		t.Fatalf("once it has words: %q", got)
	}
}

// session.visualization in a chat the bridge reads from Orca: the page of the item, in a chat closed in Orca too, and a
// refusal in the words the apps know for every other item.
func TestBridgeServesAPageOfTheJournal(t *testing.T) {
	c := newPagedChat(t)
	c.b = NewBridge(&Runtime{MetaPath: c.fake.MetaPath}, nil, startLocal{}, t.Logf)
	c.fake.SetVisual(pagedID, "latency.html", "<h1>Latency</h1>")
	c.j.Write("u1", said("user", "Which region is slow?"))
	c.j.Write("a1", replyOf("Europe:", latencyLine, `::orca-visual{file="gone.html"}`))
	ask := func(id string) (string, error) {
		raw, _ := json.Marshal(map[string]string{"session_id": "persona-codex", "item_id": id})
		page, err := c.b.request(t.Context(), "session.visualization", raw)
		html, _ := page.(string)
		return html, err
	}
	for _, closed := range []bool{false, true} {
		c.b.orcaOf["persona-codex"], c.b.closed["persona-codex"] = pagedID, closed
		if page, err := ask("2#1"); err != nil || page != orcaTheme+"<h1>Latency</h1>" {
			t.Fatalf("closed %v: %q, %v", closed, page, err)
		}
	}
	for _, id := range []string{"2#0", "2#2", "2#3", "1#0", "9#0", "latency.html", ""} {
		if page, err := ask(id); page != "" || refusalCode(err) != "not_found" {
			t.Errorf("item %q: %q, %v", id, page, err)
		}
	}
	c.fake.Stop()
	var away *rpc.Error
	if _, err := ask("2#1"); !errors.As(err, &away) || away.Code != "runtime_away" || string(away.Data) != `{"reason":"orca_away_page"}` {
		t.Errorf("Orca not running: %v", err)
	}
}

// Agents → Bots shows words: a page is called by its name there, and the owner's own words stay as typed.
func TestBotMessagesNamePages(t *testing.T) {
	c := newPagedChat(t)
	c.j.Write("u1", said("user", "Like "+latencyLine+"\n"+latencyLine))
	c.j.Write("a1", replyOf("Europe is slow.", latencyLine, "", `::orca-visual{file="load.html"}`))
	c.j.Write("a2", replyOf(latencyLine))
	var got []string
	for _, m := range botMessages(rowsOf(t, c.j), false) {
		got = append(got, m.Blocks[0].Text)
	}
	if want := []string{"Like " + latencyLine + "\n" + latencyLine, "Europe is slow.\n\nLatency by region, load.html", "Latency by region"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("messages %q", got)
	}
}
