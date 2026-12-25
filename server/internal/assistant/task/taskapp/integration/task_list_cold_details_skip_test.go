package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

type coldDetailSpy struct {
	*repositorystore.Store
	calls *atomic.Int32
}

func (s coldDetailSpy) TodoDetailsByID(ctx context.Context, ids []string) ([]db.TodoDetail, error) {
	s.calls.Add(1)
	return s.Store.TodoDetailsByID(ctx, ids)
}

func TestTaskPageSearchCacheKeySeparation(t *testing.T) {
	plain, err := w.ReadTaskPage(url.Values{"include": {"owner_rows"}})
	if err != nil {
		t.Fatal(err)
	}
	search, err := w.ReadTaskPage(url.Values{"include": {"owner_rows"}, "q": {"needle"}})
	if err != nil {
		t.Fatal(err)
	}
	if plain.HasSearch() || !search.HasSearch() {
		t.Fatalf("HasSearch mismatch: plain=%v search=%v", plain.HasSearch(), search.HasSearch())
	}
	if plain.CacheKey() == search.CacheKey() {
		t.Fatalf("search page must not share CacheKey with non-search page: both %q", plain.CacheKey())
	}
}

func TestTaskListColdClosedSkipsDetailsAndSearchRecallsColdNotes(t *testing.T) {
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := t.Context()
	database, err := db.Open(ctx, dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	if err := database.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}
	store := repositorystore.New(database)
	if err := store.PutSetting(ctx, "assistant", map[string]any{"tasks_kernel": true}); err != nil {
		t.Fatal(err)
	}

	at := time.Now().UTC().Add(-30 * 24 * time.Hour).Truncate(time.Microsecond)
	doneAt := at.Add(time.Hour)
	seed := []struct {
		row        db.TodoRow
		supervisor string
		doneWhen   []string
		state      string
		reviews    string
	}{
		{
			row:        db.TodoRow{ID: "todo_open_1", Title: "Active work", Notes: "active notes", ItemType: db.ItemTypeTask, CreatedAt: at, UpdatedAt: at},
			supervisor: "dir_example", doneWhen: []string{"Ships cleanly"}, reviews: `[]`,
		},
		{
			row:        db.TodoRow{ID: "todo_cold_done", Title: "Historical ship", Notes: "contains unique_cold_needle_alpha in notes", ItemType: db.ItemTypeTask, CreatedAt: at, UpdatedAt: doneAt, DoneAt: &doneAt, DoneBy: db.DoneByReview},
			supervisor: "dir_example", doneWhen: []string{"Verified"}, state: "accepted",
			reviews: fmt.Sprintf(`[{"at":%q,"verdict":"accepted","round":1,"note":"accepted cleanly"}]`, doneAt.Format(time.RFC3339Nano)),
		},
		{
			row:        db.TodoRow{ID: "todo_cold_cancel", Title: "Historical cancelled", Notes: "cancelled cold note", ItemType: db.ItemTypeTask, CreatedAt: at, UpdatedAt: doneAt, DoneAt: &doneAt, DoneBy: db.DoneByReview},
			supervisor: "dir_example", doneWhen: []string{"Cancelled"}, state: "cancelled",
			reviews: fmt.Sprintf(`[{"at":%q,"verdict":"cancelled","round":1,"note":"superseded by plan"}]`, doneAt.Format(time.RFC3339Nano)),
		},
		{
			row:      db.TodoRow{ID: "todo_cold_criteria", Title: "Criteria only closed", Notes: "criteria cold note", CreatedAt: at, UpdatedAt: doneAt, DoneAt: &doneAt, DoneBy: db.DoneByReview},
			doneWhen: []string{"Must pass check"}, state: "accepted",
			reviews: fmt.Sprintf(`[{"at":%q,"verdict":"accepted","round":1,"note":"ok"}]`, doneAt.Format(time.RFC3339Nano)),
		},
	}
	for _, r := range seed {
		if err := database.CreateTodo(ctx, r.row); err != nil {
			t.Fatal(err)
		}
		if err := database.PutTodoSupervision(ctx, db.TodoSupervisionRow{
			TodoID: r.row.ID, Supervisor: r.supervisor, DoneWhen: r.doneWhen, State: r.state,
			Reviews: json.RawMessage(r.reviews), UpdatedAt: doneAt,
		}); err != nil {
			t.Fatal(err)
		}
	}

	var detailCalls atomic.Int32
	svc := assistant.New(assistant.Options{
		Hub: &inboxHub{},
		Store: func() assistant.Store {
			return coldDetailSpy{Store: store, calls: &detailCalls}
		},
		Logf: func(string, ...any) {},
	})
	do := func(target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		req.Header.Set(w.RoleHeader, "full")
		res := httptest.NewRecorder()
		svc.ServeHTTP(res, req)
		return res
	}

	res := do("/api/v1/tasks?include=owner_rows&limit=200")
	if res.Code != http.StatusOK {
		t.Fatalf("non-search list: %d %s", res.Code, res.Body)
	}
	if calls := detailCalls.Load(); calls != 0 {
		t.Fatalf("non-search /api/v1/tasks called TodoDetailsByID %d times, want 0", calls)
	}
	var list w.TaskList
	if err := json.Unmarshal(res.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list.Counts.Open != 1 || list.Counts.Closed != 3 || len(list.Tasks) != 4 {
		t.Fatalf("unexpected counts/tasks without cold detail read: counts=%+v len=%d", list.Counts, len(list.Tasks))
	}
	phases := map[string]w.CoreTaskPhase{}
	for _, task := range list.Tasks {
		phases[task.ID.String()] = task.Phase
	}
	if phases["todo_cold_done"] != w.CoreTaskPhaseDone || phases["todo_cold_cancel"] != w.CoreTaskPhaseCancelled || phases["todo_cold_criteria"] != w.CoreTaskPhaseDone {
		t.Fatalf("cold closed phases mismatch: %+v", phases)
	}

	searchRes := do("/api/v1/tasks?include=owner_rows&limit=200&q=unique_cold_needle_alpha")
	if searchRes.Code != http.StatusOK {
		t.Fatalf("search list: %d %s", searchRes.Code, searchRes.Body)
	}
	if detailCalls.Load() == 0 {
		t.Fatal("search with ?q= did not hydrate cold details from TodoDetailsByID")
	}
	var searchList w.TaskList
	if err := json.Unmarshal(searchRes.Body.Bytes(), &searchList); err != nil {
		t.Fatal(err)
	}
	if len(searchList.Tasks) != 1 || searchList.Tasks[0].ID != "todo_cold_done" {
		t.Fatalf("search missed cold closed note match: %+v", searchList.Tasks)
	}
}
