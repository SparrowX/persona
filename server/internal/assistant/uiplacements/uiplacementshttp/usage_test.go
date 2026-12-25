package uiplacementshttp

import (
	"context"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements/usage"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

func TestPlacementUsageCatalogAndDay(t *testing.T) {
	now := time.Date(2026, 12, 24, 0, 0, 1, 0, time.UTC)
	owner := w.UIPlacementOwnerRef{Kind: w.UIPlacementOwnerKindHubPublic, HubScope: "test-hub", ManagerID: "carrier"}
	good := w.UIPlacementUsageBucket{Day: "2026-12-24", Scope: "web:regular", RegionID: "core/message.footer", ID: "core/message.copy", Direct: 2}
	yesterday := good
	yesterday.Day = "2026-12-23"
	in := []w.UIPlacementUsageBucket{good, yesterday}
	for _, change := range []func(*w.UIPlacementUsageBucket){
		func(b *w.UIPlacementUsageBucket) { b.Scope = "global" },
		func(b *w.UIPlacementUsageBucket) { b.Day = "2026-12-25" },
		func(b *w.UIPlacementUsageBucket) { b.Day = "2026-12-22" },
		func(b *w.UIPlacementUsageBucket) { b.ID = "core/message.unregistered" },
		func(b *w.UIPlacementUsageBucket) { b.RegionID = "core/composer.actions" },
		func(b *w.UIPlacementUsageBucket) { b.ID = "saved-prompt/fill_draft/test" },
		func(b *w.UIPlacementUsageBucket) { b.Direct = -1 },
		func(b *w.UIPlacementUsageBucket) { b.Direct = 65536 },
		func(b *w.UIPlacementUsageBucket) { b.Direct = 0 },
	} {
		b := good
		change(&b)
		in = append(in, b)
	}
	got, err := acceptedUsage(owner, presentationRecommendation(publicRecommendation(), true), in, now)
	if err != nil || len(got) != 2 || got[0] != good || got[1] != yesterday {
		t.Fatalf("accepted=%v, err=%v", got, err)
	}
}

func TestPlacementUsageClearFencesLateBatches(t *testing.T) {
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " not set")
	}
	database, err := db.Open(t.Context(), dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	mux := http.NewServeMux()
	Routes(muxBinder(mux), "carrier", func() Store { return database }, func(context.Context, w.UIPlacementInvalidation) { t.Error("usage invalidated layout") }, nil, WithUsagePool(db.Background))
	const path = w.UIPlacementsPath + "/usage"
	hub := "usage-" + string(newRevision())
	p := response[w.UIPlacementUsagePolicy](t, uiPlacementRequest(mux, "GET", path, hub, "full", nil), http.StatusOK)
	if !p.Enabled || p.Generation != 1 || p.Owner.HubScope != hub {
		t.Fatal(p)
	}
	b := w.UIPlacementUsageBucket{Day: time.Now().UTC().Format(time.DateOnly), Scope: "web:regular", RegionID: "core/message.footer", ID: "core/message.copy", Direct: 1, Overflow: 3}
	batch := w.UIPlacementUsageBatch{Owner: p.Owner, Generation: p.Generation, Buckets: []w.UIPlacementUsageBucket{b, b}}
	body := encode(t, batch)
	if got := uiPlacementRequest(mux, "POST", path, hub, "answer_only", body).Code; got != http.StatusForbidden {
		t.Fatal(got)
	}
	if got := uiPlacementRequest(mux, "POST", path, hub+"-other", "full", body).Code; got != http.StatusForbidden {
		t.Fatal(got)
	}
	results := make(chan int, 2)
	for range 2 {
		go func() { results <- uiPlacementRequest(mux, "POST", path, hub, "full", body).Code }()
	}
	for range 2 {
		if code := <-results; code != http.StatusNoContent {
			t.Fatalf("write status %d", code)
		}
	}
	check := func(direct, overflow int64) {
		t.Helper()
		var d, o int64
		err := database.QueryRow(t.Context(), "SELECT coalesce(sum(uses_direct),0)::bigint,coalesce(sum(uses_overflow),0)::bigint FROM ui_placement_usage_daily WHERE hub_scope=$1", hub).Scan(&d, &o)
		if err != nil || d != direct || o != overflow {
			t.Fatalf("totals %d %d, err=%v", d, o, err)
		}
	}
	check(4, 12)
	change := func(method string, enabled bool) {
		t.Helper()
		previous := p.Generation
		p.Enabled = enabled
		p = response[w.UIPlacementUsagePolicy](t, uiPlacementRequest(mux, method, path, hub, "full", encode(t, p)), http.StatusOK)
		if p.Generation <= previous || p.Enabled != enabled {
			t.Fatal(p)
		}
	}
	change("PATCH", false)
	check(4, 12)
	batch.Generation = p.Generation
	if got := uiPlacementRequest(mux, "POST", path, hub, "full", encode(t, batch)).Code; got != http.StatusConflict {
		t.Fatal(got)
	}
	change("DELETE", false)
	change("PATCH", true)
	if got := uiPlacementRequest(mux, "POST", path, hub, "full", body).Code; got != http.StatusConflict {
		t.Fatal(got)
	}
	check(0, 0)
}

func TestPlacementUsageRetentionWindow(t *testing.T) {
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " not set")
	}
	database, err := db.Open(t.Context(), dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	ctx := t.Context()
	now := time.Now().UTC()
	owner := w.UIPlacementOwnerRef{Kind: w.UIPlacementOwnerKindHubPublic, HubScope: "usage-retain-" + string(newRevision()), ManagerID: "retention"}
	insert := func(daysAgo int) {
		t.Helper()
		bucket := w.UIPlacementUsageBucket{
			Day:   now.AddDate(0, 0, -daysAgo).Format(time.DateOnly),
			Scope: "web:regular", RegionID: "core/message.footer", ID: "core/message.copy", Direct: 1,
		}
		if err := usage.Record(ctx, database, w.UIPlacementUsageBatch{Owner: owner, Generation: 1, Buckets: []w.UIPlacementUsageBucket{bucket}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, days := range []int{0, 89, 90, 120} {
		insert(days)
	}
	if err := usage.DeleteExpired(ctx, database, owner.ManagerID.String(), now); err != nil {
		t.Fatal(err)
	}
	var remaining int
	if err := database.QueryRow(ctx, "SELECT count(*) FROM ui_placement_usage_daily WHERE hub_scope=$1", owner.HubScope).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 2 { // today and the -89 boundary stay; -90 and older go
		t.Fatalf("retention left %d rows, want 2", remaining)
	}
}

// ServeMux routes HEAD to the GET pattern with r.Method == HEAD. HEAD must stay on the read path so a
// policy body on a HEAD request can never toggle the control row or bump its generation.
func TestPlacementUsageHeadIsReadOnly(t *testing.T) {
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " not set")
	}
	database, err := db.Open(t.Context(), dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(database.Close)
	mux := http.NewServeMux()
	Routes(muxBinder(mux), "carrier", func() Store { return database }, func(context.Context, w.UIPlacementInvalidation) {}, nil)
	const path = w.UIPlacementsPath + "/usage"
	hub := "usage-head-" + string(newRevision())

	// A bodyless HEAD is the policy read (the recorder still captures the JSON body).
	p := response[w.UIPlacementUsagePolicy](t, uiPlacementRequest(mux, "HEAD", path, hub, "full", nil), http.StatusOK)
	if !p.Enabled || p.Generation != 1 {
		t.Fatal(p)
	}

	// A HEAD carrying a disable policy must not apply it: generation and enabled stay unchanged.
	p.Enabled = false
	after := response[w.UIPlacementUsagePolicy](t, uiPlacementRequest(mux, "HEAD", path, hub, "full", encode(t, p)), http.StatusOK)
	if !after.Enabled || after.Generation != 1 {
		t.Fatalf("HEAD mutated the control row: %+v", after)
	}
}
