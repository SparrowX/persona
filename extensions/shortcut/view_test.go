package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func bigStory() story {
	return story{ID: 42, Name: "Busy story", StoryType: "feature"}
}

// A busy story has hundreds of comments, and the view is refused above wire.ItemsMost components.
func TestStoryWithManyCommentsFitsTheView(t *testing.T) {
	item := bigStory()
	for n := 1; n <= 400; n++ {
		item.Comments = append(item.Comments, comment{ID: int64(n), Text: fmt.Sprintf("comment %d", n)})
	}
	v := detailView(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3}}, pageState{StoryID: 42, Mode: "detail"}, item, nil)
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
	comments := v.Sections[len(v.Sections)-1].Items
	if len(comments) < 100 || comments[0].Text != "comment 1" {
		t.Fatalf("the comments are not kept from the first: %d", len(comments))
	}
	if last := comments[len(comments)-1].Text; !strings.HasSuffix(last, "[…]") {
		t.Fatalf("the cut is not shown: %q", last)
	}
}

// A description of hundreds of lines leaves room for the comments and fits too.
func TestStoryWithLongDescriptionFitsTheView(t *testing.T) {
	item := bigStory()
	item.Description = strings.Repeat("- [ ] step\n", 500)
	item.Comments = []comment{{ID: 1, Text: "a comment"}}
	v := detailView(&ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3}}, pageState{StoryID: 42, Mode: "detail"}, item, nil)
	if err := wire.CheckView(v); err != nil {
		t.Fatal(err)
	}
}

func enUIRequest() *ext.UIRequest {
	return &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 3}}
}

// newListApp serves a member and a story search page containing the given stories.
func newListApp(t *testing.T, items []story) *app {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/member":
			_ = json.NewEncoder(w).Encode(member{MentionName: "reader"})
		case "/search/stories":
			_ = json.NewEncoder(w).Encode(storyPage{Data: items})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return &app{client: newClient(srv.URL, testToken), receipts: newWriteStore("")}
}

func findComponentText(v *wire.View, needle string) string {
	for _, section := range v.Sections {
		for _, component := range section.Items {
			if component.Type == wire.ComponentText && strings.Contains(component.Text, needle) {
				return component.Text
			}
		}
	}
	return ""
}

// List row subtitles omit blank type and deadline fragments instead of
// leaving a dangling separator.
func TestStoryListSubtitleOmitsEmptyFields(t *testing.T) {
	cases := []struct {
		name string
		item story
		want string
	}{
		{"type and deadline", story{ID: 42, Name: "Busy story", StoryType: "feature", Deadline: "2026-11-30"}, "#42 · feature · 2026-11-30"},
		{"missing deadline", story{ID: 42, Name: "Busy story", StoryType: "feature"}, "#42 · feature"},
		{"missing story type", story{ID: 42, Name: "Busy story", Deadline: "2026-11-30"}, "#42 · 2026-11-30"},
		{"missing type and deadline", story{ID: 42, Name: "Busy story"}, "#42"},
		{"blank deadline", story{ID: 42, Name: "Busy story", StoryType: "bug", Deadline: "   "}, "#42 · bug"},
		{"blank type and deadline", story{ID: 42, Name: "Busy story", StoryType: "  "}, "#42"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := newListApp(t, []story{tc.item})
			v, err := a.page(t.Context(), enUIRequest(), pageState{})
			if err != nil {
				t.Fatal(err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatal(err)
			}
			got := ""
			for _, component := range v.Sections[0].Items {
				if component.Key == "story-42" {
					got = component.Subtitle
				}
			}
			if got == "" {
				t.Fatal("story row missing")
			}
			if got != tc.want {
				t.Fatalf("subtitle = %q, want %q", got, tc.want)
			}
		})
	}
}

// The create review preview omits the deadline label and fragment when no
// deadline is set.
func TestReviewCreateMetaLineOmitsEmptyDeadline(t *testing.T) {
	cases := []struct {
		name     string
		deadline string
		want     string
	}{
		{"with deadline", "2026-11-30", "Workflow state: 10 · Deadline (YYYY-MM-DD): 2026-11-30"},
		{"without deadline", "", "Workflow state: 10"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := &app{client: newClient("http://example.invalid", testToken), receipts: newWriteStore("")}
			st := pageState{Mode: "review-create", Name: "Draft story", WorkflowStateID: 10, StoryType: "feature", Deadline: tc.deadline}
			v, err := a.page(t.Context(), enUIRequest(), st)
			if err != nil {
				t.Fatal(err)
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatal(err)
			}
			got := findComponentText(v, "Workflow state")
			if got != tc.want {
				t.Fatalf("meta line = %q, want %q", got, tc.want)
			}
		})
	}
}

// The detail page omits empty state name, story type and deadline fields,
// including their labels, while non-empty fields keep their exact format.
func TestDetailMetaLineOmitsEmptyFields(t *testing.T) {
	workflows := sampleWorkflows()
	cases := []struct {
		name      string
		item      story
		workflows []workflow
		want      string
	}{
		{"all fields", story{ID: 42, WorkflowID: 1, WorkflowStateID: 10, StoryType: "feature", Deadline: "2026-11-30"}, workflows, "Workflow state: Backlog · Type: feature · Deadline (YYYY-MM-DD): 2026-11-30"},
		{"missing deadline", story{ID: 42, WorkflowID: 1, WorkflowStateID: 10, StoryType: "feature"}, workflows, "Workflow state: Backlog · Type: feature"},
		{"empty state name", story{ID: 42, WorkflowID: 1, WorkflowStateID: 999, StoryType: "bug", Deadline: "2026-11-30"}, workflows, "Type: bug · Deadline (YYYY-MM-DD): 2026-11-30"},
		{"empty story type", story{ID: 42, WorkflowID: 1, WorkflowStateID: 10, Deadline: "2026-11-30"}, workflows, "Workflow state: Backlog · Deadline (YYYY-MM-DD): 2026-11-30"},
		{"only deadline", story{ID: 42, WorkflowID: 9, WorkflowStateID: 99, Deadline: "2026-11-30"}, workflows, "Deadline (YYYY-MM-DD): 2026-11-30"},
		{"only state", story{ID: 42, WorkflowID: 1, WorkflowStateID: 10}, workflows, "Workflow state: Backlog"},
		{"all fields empty", story{ID: 42}, workflows, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := detailView(enUIRequest(), pageState{StoryID: 42}, tc.item, tc.workflows)
			if err := wire.CheckView(v); err != nil {
				t.Fatal(err)
			}
			got := ""
			for _, component := range v.Sections[0].Items {
				if component.Type == wire.ComponentText {
					got = component.Text
					break
				}
			}
			if got != tc.want {
				t.Fatalf("meta line = %q, want %q", got, tc.want)
			}
			if strings.HasSuffix(got, "· ") || strings.HasSuffix(got, "·") || strings.HasSuffix(got, ": ") {
				t.Fatalf("meta line keeps a dangling separator or empty label: %q", got)
			}
		})
	}
}

func TestJoinNonEmpty(t *testing.T) {
	cases := []struct {
		parts []string
		want  string
	}{
		{[]string{"#42", "feature", "2026-11-30"}, "#42 · feature · 2026-11-30"},
		{[]string{"#42", "", "   "}, "#42"},
		{[]string{"", ""}, ""},
		{[]string{" a ", "b"}, " a  · b"},
	}
	for _, tc := range cases {
		if got := joinNonEmpty(tc.parts...); got != tc.want {
			t.Fatalf("joinNonEmpty(%q) = %q, want %q", tc.parts, got, tc.want)
		}
	}
}

func TestStateChoicesOmitsBlankWorkflowName(t *testing.T) {
	choices := stateChoices([]workflow{{ID: 1, Name: "", States: []state{{ID: 10, Name: "Backlog"}}}}, 0)
	if len(choices) != 1 || choices[0].Title != "Backlog" {
		t.Fatalf("choices = %+v, want a single Backlog choice", choices)
	}
	choices = stateChoices(sampleWorkflows(), 1)
	if len(choices) == 0 || choices[0].Title != "Default · Backlog" {
		t.Fatalf("choices = %+v, want Default · Backlog unchanged", choices)
	}
}
