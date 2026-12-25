package healthtell

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

func TestMain(m *testing.M) {
	os.Exit(dbtest.Main(m))
}

func openTellDB(t *testing.T) *db.DB {
	t.Helper()
	if os.Getenv(dbtest.Env) == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	database, err := db.Open(t.Context(), os.Getenv(dbtest.Env), db.ManagerSet)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { database.Close() })
	return database
}

// TestDeliverClaimedPostgresLedger runs the claimed delivery against the real health_tells table: the insert,
// target/session reservation, result CAS and receipt lookup all use SQL, and a duplicate client key never sends
// twice.
func TestDeliverClaimedPostgresLedger(t *testing.T) {
	database := openTellDB(t)
	c, h, _ := newFake(t)
	h.SetStore(database)
	host := &claimedHost{fakeHost: h}
	c.host = host
	ctx := context.Background()

	d, err := c.DeliverClaimed(ctx, "tell-pg-1", "postgres sentence", "health-tell:tell-pg-1")
	if err != nil || !d.accepted {
		t.Fatalf("delivery = %+v err=%v", d, err)
	}
	if len(h.starts) != 1 {
		t.Fatalf("starts = %v, want one", h.starts)
	}

	// The ledger row is real and the receipt lookup works by idempotency key after a restart.
	row, found, err := database.HealthTellByClientID(ctx, "health-tell:tell-pg-1")
	if err != nil || !found || row.Status != assistantwire.HealthTellDelivered {
		t.Fatalf("ledger row = %+v found=%v err=%v", row, found, err)
	}
	if row.SessionID == "" || row.MachineID != "mac" {
		t.Fatalf("reservation missing: %+v", row)
	}
	found, id, accepted, at, err := c.ClaimedReceipt(ctx, "health-tell:tell-pg-1")
	if err != nil || !found || !accepted || id != "health-tell:tell-pg-1" || at.IsZero() {
		t.Fatalf("receipt = found=%v id=%q accepted=%v at=%v err=%v", found, id, accepted, at, err)
	}

	// Retry after a lost acknowledgement returns the terminal ledger without another start.
	d2, err := c.DeliverClaimed(ctx, "tell-pg-1", "postgres sentence", "health-tell:tell-pg-1")
	if err != nil || !d2.accepted {
		t.Fatalf("replay = %+v err=%v", d2, err)
	}
	if len(h.starts) != 1 {
		t.Fatalf("duplicate start: %v", h.starts)
	}
}

// TestDeliverClaimedPostgresDisabledAndOrder verifies the SQL pending queue order used when Health is re-enabled and
// that a disabled gate writes nothing; failed rows never return to the pending queue.
func TestDeliverClaimedPostgresDisabledAndOrder(t *testing.T) {
	database := openTellDB(t)
	c, h, _ := newFake(t)
	h.SetStore(database)
	host := &claimedHost{fakeHost: h, disabled: true}
	c.host = host
	ctx := context.Background()

	if _, err := c.DeliverClaimed(ctx, "tell-disabled", "x", "health-tell:tell-disabled"); !errors.Is(err, ErrHealthDisabled) {
		t.Fatalf("disabled err = %v", err)
	}
	if rows, err := database.HealthTellsPending(ctx, 10); err != nil || len(rows) != 0 {
		t.Fatalf("disabled wrote rows: %+v err=%v", rows, err)
	}

	host.disabled = false
	for i, id := range []string{"tell-a", "tell-b", "tell-failed"} {
		_, _, err := database.InsertHealthTell(ctx, db.HealthTell{
			ID: id, ClientID: "health-tell:" + id, Text: id,
			CreatedAt: time.Now().Add(time.Duration(i) * time.Second),
			UpdatedAt: time.Now(),
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if changed, err := database.SetHealthTellResult(ctx, "tell-failed", assistantwire.HealthTellFailed,
		"", "", "attempts exhausted", false); err != nil || !changed {
		t.Fatalf("mark failed: changed=%v err=%v", changed, err)
	}
	pending, err := database.HealthTellsPending(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 2 || pending[0].ID != "tell-a" || pending[1].ID != "tell-b" {
		t.Fatalf("pending order = %+v", pending)
	}

	c.healthTellRound(ctx, database)
	if len(h.starts) != 2 {
		t.Fatalf("enabled round starts = %d (%v), want 2", len(h.starts), h.starts)
	}
	for _, id := range []string{"tell-a", "tell-b"} {
		row, found, err := database.HealthTellByID(ctx, id)
		if err != nil || !found || row.Status != assistantwire.HealthTellDelivered {
			t.Fatalf("%s = %+v found=%v err=%v", id, row, found, err)
		}
	}
	failed, _, err := database.HealthTellByID(ctx, "tell-failed")
	if err != nil || failed.Status != assistantwire.HealthTellFailed {
		t.Fatalf("failed row must stay terminal: %+v err=%v", failed, err)
	}
}
