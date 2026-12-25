package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// childFake serves a page whose blocks include a subpage and an inline database in the shape the Notion API
// documents: child_page and child_database carry their title as a plain string, and a subpage reports children.
func childFake(t *testing.T) (*app, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/pages/hub":
			fmt.Fprint(w, `{"object":"page","id":"hub","url":"https://www.notion.so/hub","properties":{"title":{"title":[{"plain_text":"Home"}]}}}`)
		case "/blocks/hub/children":
			fmt.Fprint(w, `{"object":"list","results":[`+
				`{"object":"block","id":"b-intro","type":"paragraph","has_children":false,"paragraph":{"rich_text":[{"plain_text":"Start here"}]}},`+
				`{"object":"block","id":"sub-1","type":"child_page","has_children":true,"child_page":{"title":"Reading list"}},`+
				`{"object":"block","id":"db-1","type":"child_database","has_children":false,"child_database":{"title":"Tasks"}},`+
				`{"object":"block","id":"sub-2","type":"child_page","has_children":false,"child_page":{"title":""}}`+
				`],"has_more":false,"next_cursor":null}`)
		default:
			// A subpage's own blocks: reading them would inline another page into this one.
			fmt.Fprint(w, `{"object":"list","results":[{"object":"block","id":"inner","type":"paragraph","has_children":false,"paragraph":{"rich_text":[{"plain_text":"Inside the subpage"}]}}],"has_more":false,"next_cursor":null}`)
		}
	}))
	t.Cleanup(srv.Close)
	a := &app{client: newClient(srv.URL, testSecret), receipts: newWriteStore("")}
	return a, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), paths...)
	}
}

func TestReadListsSubpagesAndDatabasesByTitleAndID(t *testing.T) {
	a, paths := childFake(t)
	text, err := a.callTool(t.Context(), "notion_read", json.RawMessage(`{"id":"hub"}`))
	if err != nil {
		t.Fatalf("notion_read on a page with a subpage: %v", err)
	}
	for _, want := range []string{
		"Start here",
		"[Subpage: Reading list] ID: sub-1",
		"[Database: Tasks]\n",
		"[Subpage: Untitled] ID: sub-2",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("notion_read is missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "Inside the subpage") {
		t.Errorf("notion_read inlined the subpage's own content:\n%s", text)
	}
	for _, p := range paths() {
		if p != "/pages/hub" && p != "/blocks/hub/children" {
			t.Errorf("unexpected request %s: a subpage is read on request, not with its parent", p)
		}
	}
}

func TestDetailViewShowsPageWithSubpage(t *testing.T) {
	a, _ := childFake(t)
	v, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6,
		State: ext.EncodeState(pageState{Mode: "detail", PageID: "hub"})}})
	if err != nil {
		t.Fatalf("detail view of a page with a subpage: %v", err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("CheckView: %v", err)
	}
	var found bool
	for _, item := range v.Sections[0].Items {
		found = found || strings.Contains(item.Text, "[Subpage: Reading list]")
	}
	if !found {
		t.Fatalf("detail view does not list the subpage: %+v", v.Sections[0].Items)
	}
}

// A level longer than the read cap ends with a marker instead of looking complete.
func TestReadMarksALevelCutAtTheCap(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		n := calls
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"results":[{"id":"b-%d","type":"paragraph","has_children":false,"paragraph":{"rich_text":[{"plain_text":"line %d"}]}}],"has_more":true,"next_cursor":"c-%d"}`, n, n, n)
	}))
	defer srv.Close()
	a := &app{client: newClient(srv.URL, testSecret), receipts: newWriteStore("")}

	lines, err := a.readBlocks(t.Context(), "long", 0)
	if err != nil {
		t.Fatal(err)
	}
	if calls != blockPages {
		t.Fatalf("read %d result pages, want %d", calls, blockPages)
	}
	if len(lines) != blockPages+1 || lines[len(lines)-1] != moreBlocks {
		t.Fatalf("lines = %q, want %d lines and then the marker", lines, blockPages)
	}

	// A level that ends within the cap carries no marker.
	a2, _ := childFake(t)
	short, err := a2.readBlocks(t.Context(), "hub", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range short {
		if line == moreBlocks {
			t.Fatalf("a complete level is marked as cut: %q", short)
		}
	}
}
