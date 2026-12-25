package codexqueue_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"testing"

	"github.com/nwverse/persona/server/internal/node/codexqueue"
)

// listCallRecord captures the thread id and cursor observed on one
// thread/queue/list call.
type listCallRecord struct {
	threadID string
	cursor   string
}

// pagedListCall answers thread/queue/list calls from a cursor-keyed script.
// The params and result types are unexported, so the stub crosses the package
// boundary through JSON, exactly as the app-server wire does.
func pagedListCall(t *testing.T, pages map[string]string) (codexqueue.QueueCall, *[]listCallRecord) {
	t.Helper()
	var calls []listCallRecord
	call := func(ctx context.Context, method string, params any, result any) error {
		if method != "thread/queue/list" {
			t.Fatalf("method = %q, want thread/queue/list", method)
		}
		var req struct {
			ThreadID string `json:"threadId"`
			Cursor   string `json:"cursor"`
		}
		raw, err := json.Marshal(params)
		if err != nil {
			t.Fatalf("marshal params: %v", err)
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Fatalf("decode params %s: %v", raw, err)
		}
		calls = append(calls, listCallRecord{threadID: req.ThreadID, cursor: req.Cursor})
		pageJSON, ok := pages[req.Cursor]
		if !ok {
			t.Fatalf("unexpected cursor %q in call %d", req.Cursor, len(calls))
		}
		if err := json.Unmarshal([]byte(pageJSON), result); err != nil {
			t.Fatalf("decode page: %v", err)
		}
		return nil
	}
	return call, &calls
}

func entryJSON(id, text string) string {
	return `{"id":"` + id + `","input":[{"type":"text","text":"` + text + `"}]}`
}

func TestListAllAccumulatesPagesAndForwardsCursor(t *testing.T) {
	pages := map[string]string{
		"":   `{"data":[` + entryJSON("q1", "one") + `],"nextCursor":"c1"}`,
		"c1": `{"data":[` + entryJSON("q2", "two") + `],"nextCursor":"c2"}`,
		"c2": `{"data":[` + entryJSON("q3", "three") + `],"nextCursor":""}`,
	}
	call, calls := pagedListCall(t, pages)

	entries, err := codexqueue.ListAll(context.Background(), call, "thread-1")
	if err != nil {
		t.Fatalf("ListAll error: %v", err)
	}
	if got := entryIDs(entries); !reflect.DeepEqual(got, []string{"q1", "q2", "q3"}) {
		t.Fatalf("entry order = %v, want [q1 q2 q3]", got)
	}
	wantCalls := []listCallRecord{
		{threadID: "thread-1", cursor: ""},
		{threadID: "thread-1", cursor: "c1"},
		{threadID: "thread-1", cursor: "c2"},
	}
	if !reflect.DeepEqual(*calls, wantCalls) {
		t.Fatalf("calls = %+v, want %+v", *calls, wantCalls)
	}
}

func TestListAllEmptyFirstPage(t *testing.T) {
	pages := map[string]string{
		"": `{"data":[],"nextCursor":""}`,
	}
	call, calls := pagedListCall(t, pages)

	entries, err := codexqueue.ListAll(context.Background(), call, "thread-empty")
	if err != nil {
		t.Fatalf("ListAll error: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("entries = %v, want empty", entries)
	}
	if len(*calls) != 1 || (*calls)[0].cursor != "" || (*calls)[0].threadID != "thread-empty" {
		t.Fatalf("calls = %+v, want one initial call", *calls)
	}
}

func TestListAllSinglePage(t *testing.T) {
	pages := map[string]string{
		"": `{"data":[` + entryJSON("q-only", "only") + `],"nextCursor":""}`,
	}
	call, calls := pagedListCall(t, pages)

	entries, err := codexqueue.ListAll(context.Background(), call, "thread-single")
	if err != nil {
		t.Fatalf("ListAll error: %v", err)
	}
	if got := entryIDs(entries); !reflect.DeepEqual(got, []string{"q-only"}) {
		t.Fatalf("entries = %v, want [q-only]", got)
	}
	if len(*calls) != 1 {
		t.Fatalf("calls = %d, want 1 (terminal page must not be followed)", len(*calls))
	}
}

func TestListAllStopsAtMaxPages(t *testing.T) {
	// Every page advertises another cursor, so the listing cannot terminate.
	pages := make(map[string]string, codexqueue.MaxQueuePages)
	cursor := ""
	for i := range codexqueue.MaxQueuePages {
		next := "c" + strconv.Itoa(i+1)
		pages[cursor] = `{"data":[` + entryJSON("q"+strconv.Itoa(i), "x") + `],"nextCursor":"` + next + `"}`
		cursor = next
	}
	call, calls := pagedListCall(t, pages)

	entries, err := codexqueue.ListAll(context.Background(), call, "thread-too-many")
	if !errors.Is(err, codexqueue.ErrQueueTooManyPages) {
		t.Fatalf("err = %v, want ErrQueueTooManyPages", err)
	}
	if entries != nil {
		t.Fatalf("entries on overflow = %v, want nil", entries)
	}
	if len(*calls) != codexqueue.MaxQueuePages {
		t.Fatalf("calls = %d, want %d", len(*calls), codexqueue.MaxQueuePages)
	}
	last := (*calls)[len(*calls)-1]
	if want := "c" + strconv.Itoa(codexqueue.MaxQueuePages-1); last.cursor != want {
		t.Fatalf("last cursor = %q, want %q", last.cursor, want)
	}
}

func TestListAllAcceptsExactlyMaxPages(t *testing.T) {
	// The bound is on follow-up cursors: MaxQueuePages terminal pages succeed.
	pages := make(map[string]string, codexqueue.MaxQueuePages)
	cursor := ""
	for i := range codexqueue.MaxQueuePages {
		next := ""
		if i < codexqueue.MaxQueuePages-1 {
			next = "c" + strconv.Itoa(i+1)
		}
		pages[cursor] = `{"data":[` + entryJSON("q"+strconv.Itoa(i), "x") + `],"nextCursor":"` + next + `"}`
		cursor = next
	}
	call, calls := pagedListCall(t, pages)

	entries, err := codexqueue.ListAll(context.Background(), call, "thread-exact")
	if err != nil {
		t.Fatalf("ListAll error: %v", err)
	}
	if len(entries) != codexqueue.MaxQueuePages {
		t.Fatalf("entries = %d, want %d", len(entries), codexqueue.MaxQueuePages)
	}
	if len(*calls) != codexqueue.MaxQueuePages {
		t.Fatalf("calls = %d, want %d", len(*calls), codexqueue.MaxQueuePages)
	}
}

func TestListAllPropagatesCallError(t *testing.T) {
	want := errors.New("wire closed")
	call := func(context.Context, string, any, any) error { return want }
	entries, err := codexqueue.ListAll(context.Background(), call, "thread-err")
	if !errors.Is(err, want) {
		t.Fatalf("err = %v, want %v", err, want)
	}
	if entries != nil {
		t.Fatalf("entries = %v, want nil", entries)
	}
}

func entryIDs(entries []codexqueue.Entry) []string {
	ids := make([]string, 0, len(entries))
	for _, e := range entries {
		ids = append(ids, e.ID())
	}
	return ids
}
