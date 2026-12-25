package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Serve 50 unrelated tasks per page, with matches only on the last page.
func paginatedTasks(t *testing.T, pages int, last []task) (*app, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/tasks" || q.Has("query") || q.Get("limit") != "50" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		}
		page := int(calls.Add(1))
		want := ""
		if page > 1 {
			want = fmt.Sprintf("page-%d", page)
		}
		if q.Get("cursor") != want || page > pages {
			t.Errorf("request %d: unexpected cursor %q", page, q.Get("cursor"))
			http.Error(w, "bad cursor", http.StatusBadRequest)
			return
		}
		batch, next := last, ""
		if page < pages {
			batch = make([]task, 50)
			for i := range batch {
				batch[i] = task{ID: fmt.Sprintf("%d-%d", page, i), Content: "Unrelated"}
			}
			next = fmt.Sprintf("page-%d", page+1)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": batch, "next_cursor": next})
	}))
	t.Cleanup(srv.Close)
	return &app{client: newClient(srv.URL, testToken), at: time.Now()}, &calls
}

func TestFilteredTaskPagination(t *testing.T) {
	now := time.Now().UTC()
	last := []task{
		{ID: "1", Content: "Due today", Due: &dueDate{Date: now.Format(time.DateOnly)}},
		{ID: "2", Content: "Past due", Due: &dueDate{Date: now.AddDate(0, 0, -1).Format(time.DateOnly)}},
		{ID: "3", Content: "Due tomorrow", Due: &dueDate{Date: now.AddDate(0, 0, 1).Format(time.DateOnly)}},
		{ID: "4", Content: "Search hit", Description: "Needle"},
	}
	for _, tc := range []struct {
		view, query, want string
		pages             int
	}{
		{"today", "", "Due today", 1},
		{"today", "", "Due today", 2},
		{"overdue", "", "Past due", 2},
		{"upcoming", "", "Due tomorrow", 2},
		{"search", "needle", "Search hit", 2},
		{"search", "needle", "Search hit", 6},
		{"search", "needle", "", 7},
	} {
		for _, path := range []string{"page", "tool"} {
			t.Run(fmt.Sprintf("%s/%s/%d", path, tc.view, tc.pages), func(t *testing.T) {
				a, calls := paginatedTasks(t, tc.pages, last)
				r := &ext.UIRequest{UIParams: wire.UIParams{TZ: "UTC", Locale: "en"}}
				var output string
				if path == "page" {
					v, err := a.page(t.Context(), r, pageState{View: tc.view, Query: tc.query})
					if err != nil {
						t.Fatal(err)
					}
					if err := wire.CheckView(v); err != nil {
						t.Fatal(err)
					}
					for _, item := range v.Sections[0].Items {
						output += item.Title + item.Text + "\n"
					}
				} else {
					args, _ := json.Marshal(map[string]string{"view": tc.view, "query": tc.query})
					var err error
					output, err = a.callTool(t.Context(), r, "todoist_tasks", args)
					if err != nil {
						t.Fatal(err)
					}
				}
				if got := int(calls.Load()); got != min(tc.pages, 6) {
					t.Fatalf("got %d task requests", got)
				}
				if strings.Contains(output, "Incomplete results") != (tc.pages > 6) ||
					!strings.Contains(output, tc.want) || strings.Contains(output, "Unrelated") ||
					(tc.pages > 6 && strings.Contains(output, "Search hit")) {
					t.Fatalf("unexpected results: %s", output)
				}
			})
		}
	}
}

func TestMoreFilteredMatches(t *testing.T) {
	last := []task{{ID: "51", Content: "Last unrelated task"}}
	r := &ext.UIRequest{UIParams: wire.UIParams{TZ: "UTC", Locale: "en"}}
	for page := range 2 {
		a, _ := paginatedTasks(t, 2, last)
		v, err := a.page(t.Context(), r, pageState{View: "search", Query: "unrelated", Pages: page})
		if err != nil {
			t.Fatal(err)
		}
		section := v.Sections[0]
		if (section.More != nil) != (page == 0) {
			t.Fatalf("unexpected load more action on page %d", page)
		}
		if page == 0 && len(section.Items) != 51 {
			t.Fatalf("expected create button and 50 matches, got %d items", len(section.Items))
		}
		if page == 1 && (len(section.Items) != 2 || section.Items[1].Title != last[0].Content) {
			t.Fatalf("expected only the final match after the create button, got %+v", section.Items)
		}
	}
}
