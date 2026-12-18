package usage

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
)

var _ batchSettingsReader = (*db.DB)(nil)

func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

// Verify the production batch read and write path using a fresh manager after the first store is closed.
func TestSessionUsagePostgres(t *testing.T) {
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " not set")
	}
	open := func() *db.DB {
		store, err := db.Open(t.Context(), dsn, db.ManagerSet)
		if err != nil {
			t.Fatal(err)
		}
		return store
	}
	store := open()
	h, c := newManager(t)
	h.SetStore(store)
	now := time.Now()
	c.now = func() time.Time { return now }
	c.links = func(ctx context.Context, id string, add func(string, string, string)) (bool, error) {
		add("one", "a", "First")
		add("one", "b", "Second")
		return true, nil
	}
	c.routes()
	h.HandleCalls(func(context.Context, string, string, any) (any, error) {
		return []proto.SessionUsage{snapshot("a", row("shared", 1e6)), snapshot("b", row("shared", 1e6), row("extra", 1e6))}, nil
	})
	const path = "/api/v1/tasks/example/usage"
	initial := get[assistantwire.TodoUsageDetail](t, h, path).Summary
	if initial.Usage.Total != 2e6 || initial.Stale || initial.Partial {
		t.Fatalf("first read: %+v", initial)
	}
	// One answer is missing. Its last good snapshot must survive while the other one advances.
	h.HandleCalls(func(context.Context, string, string, any) (any, error) {
		return []proto.SessionUsage{snapshot("a", row("shared", 1e6), row("new", 1e6))}, nil
	})
	now = now.Add(2 * time.Minute)
	next := get[assistantwire.TodoUsageDetail](t, h, path)
	if next.Summary.Usage.Total != 3e6 || next.Sessions[0].Stale || !next.Sessions[1].Stale {
		t.Fatalf("partial reply: %+v", next)
	}
	override := `{"models":{"claude-opus-5-5":{"input":3,"output":20,"cache_read":0.2,"cache_write":5}}}`
	if w := call(t, h, "PUT", "/api/v1/usage/prices", override); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	store.Close()

	restarted, other := newManager(t)
	fresh := open()
	t.Cleanup(fresh.Close)
	restarted.SetStore(fresh)
	restarted.SetDevices(assistantwire.Device{ID: "one"})
	other.links = c.links
	other.routes()
	got := get[assistantwire.TodoUsageDetail](t, restarted, path).Summary
	if got.Usage.Total != 3e6 || !got.Stale || got.Partial || !got.Custom || got.Usage.Usd == nil || *got.Usage.Usd != 9 {
		t.Fatalf("offline after restart with custom prices: %+v", got)
	}
}
