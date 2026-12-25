package uiplacementshttp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/uiplacements/usage"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

func TestUsageQueryValidationBeforeStorage(t *testing.T) {
	s := Setting{store: func() Store { t.Fatal("invalid query reached storage"); return nil }}
	for _, value := range []string{
		`{}`,
		`{"owner":"hub_public","scope":"global"}`,
		`{"owner":"hub_public","scope":"web:regular","window":"365d"}`,
		`{"owner":"unknown","scope":"web:regular"}`,
		`{"owner":"hub_public","scope":"web:regular","manager_id":"other"}`,
		`{"owner":"hub_public","scope":"web:regular","user_requested":true}`,
		`{"owner":"hub_public","scope":"web:regular","cursor":"not-base64!"}`,
		`{"owner":"hub_public","scope":"web:regular","cursor":"` + base64.RawURLEncoding.EncodeToString([]byte("only-region")) + `"}`,
		`{"owner":"hub_public","scope":"web:regular","region_id":"core/a","cursor":"` + base64.RawURLEncoding.EncodeToString([]byte("core/b\x00id")) + `"}`,
	} {
		if _, err := s.GetUsage(t.Context(), json.RawMessage(value)); !errors.Is(err, errUsageQuery) {
			t.Fatalf("value %s: expected errUsageQuery, got %v", value, err)
		}
	}
}

func TestUsageCursorRoundTrip(t *testing.T) {
	position := usage.NewPosition("core/message.footer", "core/message.copy")
	cursor := encodeUsageCursor(position)
	got, ok := decodeUsageCursor(cursor)
	if !ok || got != position {
		t.Fatalf("cursor round trip: %+v %v", got, ok)
	}
	for _, bad := range []string{"", "!!!", base64.RawURLEncoding.EncodeToString([]byte("no-separator")), base64.RawURLEncoding.EncodeToString([]byte("\x00id"))} {
		if _, ok := decodeUsageCursor(bad); ok {
			t.Fatalf("accepted bad cursor %q", bad)
		}
	}
}

func TestUsageRowsAreRawAggregatesOnly(t *testing.T) {
	page := usage.NewReport(
		w.UIPlacementOwnerKindHubPublic, "web:regular", true, true, "", "",
		[]usage.Total{usage.NewTotal(usage.NewPosition("core/message.footer", "core/message.copy"), 2, 1)}, nil)
	raw, err := encodeUsageSettings(page, "30d")
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Rows []map[string]any `json:"rows"`
	}
	if json.Unmarshal([]byte(raw), &decoded) != nil || len(decoded.Rows) != 1 {
		t.Fatal(raw)
	}
	row := decoded.Rows[0]
	if len(row) != 4 {
		t.Fatalf("row must project exactly id/direct/overflow/total, got %v", row)
	}
	if row["id"] != "core/message.copy" || row["direct"].(float64) != 2 || row["overflow"].(float64) != 1 || row["total"].(float64) != 3 {
		t.Fatalf("unexpected aggregate row %v", row)
	}
	if _, hasRegion := row["region_id"]; hasRegion {
		t.Fatalf("region_id must not be a row column: %v", row)
	}
}

func TestUsageByteBudgetAndCursor(t *testing.T) {
	rows := make([]usage.Total, 0, usage.PageSize)
	for i := range usage.PageSize {
		rows = append(rows, usage.NewTotal(usage.NewPosition("core/message.footer", w.UIPlacementID(fmt.Sprintf("%s%03d", strings.Repeat("x", 180), i))), 1, 3))
	}
	page := usage.NewReport(w.UIPlacementOwnerKindHubPublic, "web:compact", true, true, "", "", rows, nil)
	raw, err := encodeUsageSettings(page, "30d")
	var got usageSettingsReport
	if err != nil || len(raw) > maxUsageBytes || json.Unmarshal([]byte(raw), &got) != nil || len(got.Rows) == 0 || len(got.Rows) >= usage.PageSize || got.Cursor == "" {
		t.Fatal(len(raw), err)
	}
	cursor, ok := decodeUsageCursor(got.Cursor)
	if !ok || cursor.ID().String() != got.Rows[len(got.Rows)-1].ID {
		t.Fatal("cursor must continue after the last returned row")
	}
	if !got.ObservedOnly || got.Window != "30d" {
		t.Fatal("envelope lost reporting metadata")
	}
}

func TestUsageReadIsolationAndCalendarWindow(t *testing.T) {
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
	owner := w.UIPlacementOwnerRef{Kind: w.UIPlacementOwnerKindHubPublic, HubScope: "usage-" + string(newRevision()), ManagerID: "carrier"}
	now := time.Now().UTC()
	q := usage.NewQuery(owner.Kind, "web:regular", "7d", "", nil)
	allowed := map[w.UIPlacementTarget]bool{{Scope: q.Scope(), RegionID: "core/message.footer", ID: "core/message.copy"}: true}
	b := w.UIPlacementUsageBucket{Scope: q.Scope(), RegionID: "core/message.footer", ID: "core/message.copy", Direct: 2, Overflow: 1}
	record := func(o w.UIPlacementOwnerRef, bucket w.UIPlacementUsageBucket, days int) {
		t.Helper()
		bucket.Day = now.AddDate(0, 0, -days).Format(time.DateOnly)
		if err := usage.Record(ctx, database, w.UIPlacementUsageBatch{Owner: o, Generation: 1, Buckets: []w.UIPlacementUsageBucket{bucket}}); err != nil {
			t.Fatal(err)
		}
	}
	record(owner, b, 0)
	record(owner, b, 6)
	record(owner, b, 7)
	other := owner
	other.ManagerID = "other"
	record(other, b, 0)
	other = owner
	other.Kind = w.UIPlacementOwnerKindAssistantPrivate
	record(other, b, 0)
	unknown := b
	unknown.ID = "removed"
	record(owner, unknown, 0)
	check := func(direct int64) {
		t.Helper()
		page, err := usage.Read(ctx, database, owner, q, allowed, now)
		if err != nil || len(page.Rows()) != 1 || page.Rows()[0].Direct() != direct || page.Rows()[0].Overflow() != direct/2 {
			t.Fatal(page, err)
		}
	}
	check(4)
	setting := NewSetting(owner.ManagerID.String(), func(context.Context) w.Hello { return w.Hello{UIPlacementsOwner: owner} }, func() Store { return database }, nil)
	input := json.RawMessage(`{"owner":"hub_public","scope":"web:regular","window":"7d"}`)
	get := func() usageSettingsReport {
		t.Helper()
		raw, err := setting.GetUsage(ctx, input)
		var report usageSettingsReport
		if err != nil || json.Unmarshal([]byte(raw), &report) != nil {
			t.Fatal(raw, err)
		}
		return report
	}
	if page := get(); len(page.Rows) != 1 || page.Rows[0].Direct != 4 || page.Rows[0].Overflow != 2 || page.Rows[0].Total != 6 || !page.ObservedOnly {
		t.Fatal(page)
	}
	q = usage.NewQuery(owner.Kind, "web:regular", "30d", "", nil)
	check(6)
	if _, err := usage.Change(ctx, database, w.UIPlacementUsagePolicy{Owner: owner, Generation: 1, Enabled: false}, false); err != nil {
		t.Fatal(err)
	}
	if page := get(); page.Enabled || len(page.Rows) != 0 {
		t.Fatal(page)
	}
}

func TestUsageRegionFilterAndCursor(t *testing.T) {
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
	owner := w.UIPlacementOwnerRef{Kind: w.UIPlacementOwnerKindHubPublic, HubScope: "usage-cursor-" + string(newRevision()), ManagerID: "carrier"}
	now := time.Now().UTC()
	for _, entry := range []struct{ region, id string }{
		{"core/message.footer", "core/message.copy"},
		{"core/message.footer", "core/message.fork"},
		{"core/composer.actions", "core/composer.send"},
	} {
		bucket := w.UIPlacementUsageBucket{Day: now.Format(time.DateOnly), Scope: "web:regular", RegionID: w.UIPlacementRegionID(entry.region), ID: w.UIPlacementID(entry.id), Direct: 1}
		if err := usage.Record(ctx, database, w.UIPlacementUsageBatch{Owner: owner, Generation: 1, Buckets: []w.UIPlacementUsageBucket{bucket}}); err != nil {
			t.Fatal(err)
		}
	}
	setting := NewSetting(owner.ManagerID.String(), func(context.Context) w.Hello { return w.Hello{UIPlacementsOwner: owner} }, func() Store { return database }, nil)
	// Region filter narrows to one region's two entries.
	raw, err := setting.GetUsage(ctx, json.RawMessage(`{"owner":"hub_public","scope":"web:regular","region_id":"core/message.footer"}`))
	if err != nil {
		t.Fatal(err)
	}
	var page usageSettingsReport
	if json.Unmarshal([]byte(raw), &page) != nil || len(page.Rows) != 2 {
		t.Fatal(raw)
	}
	// An opaque cursor pages consistently with the keyset order.
	cursor := encodeUsageCursor(usage.NewPosition("core/message.footer", "core/message.copy"))
	raw, err = setting.GetUsage(ctx, json.RawMessage(`{"owner":"hub_public","scope":"web:regular","region_id":"core/message.footer","cursor":"`+cursor+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	if json.Unmarshal([]byte(raw), &page) != nil || len(page.Rows) != 1 || page.Rows[0].ID != "core/message.fork" {
		t.Fatal(raw)
	}
}
