package healthtell

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/healthhost"
)

func openCardDB(t *testing.T) *db.DB {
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

func seedLiveCard(t *testing.T, database *db.DB, conversation, id string, view string, at time.Time) *db.AssistantViewRow {
	t.Helper()
	row := db.AssistantViewRow{
		ID: id, Conversation: conversation, MachineID: "mac",
		View: json.RawMessage(view), Version: 1, CreatedAt: at, UpdatedAt: at,
	}
	feed := db.FeedRow{ID: "feed-" + id, Conversation: conversation, At: at, Kind: "view", Ref: id}
	if err := database.CreateAssistantView(t.Context(), row, feed); err != nil {
		t.Fatalf("create card: %v", err)
	}
	return &row
}

func feedCount(t *testing.T, database *db.DB, conversation, ref string) int {
	t.Helper()
	var n int
	if err := database.QueryRow(t.Context(),
		`SELECT count(*) FROM assistant_feed WHERE conversation=$1 AND ref=$2`, conversation, ref).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestApplySettlementPostgresCAS drives the real assistant_views CAS and the versioned replay path. The plugin
// settlement is receipt-first, so a stale snapshot must only reconcile the projection and never duplicate the feed.
func TestApplySettlementPostgresCAS(t *testing.T) {
	database := openCardDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	conv, id := "conv-card-cas", "card-cas-1"
	seedLiveCard(t, database, conv, id, `{"phase":"draft"}`, now)

	// Fresh snapshot writes through and advances the version.
	live, err := database.AssistantCard(ctx, conv, id)
	if err != nil {
		t.Fatal(err)
	}
	settlement := healthSettlement(`{"phase":"done","sets":[3]}`, now.Add(time.Second))
	proj, err := ApplySettlement(ctx, database, live, settlement, now)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if proj.Replayed() || proj.Row().Version != 2 {
		t.Fatalf("projection = %+v", proj)
	}
	if n := feedCount(t, database, conv, id); n != 1 {
		t.Fatalf("feed rows = %d, want 1 (projection update must not add feed)", n)
	}

	// Another projection writer wins with a different view; the stale snapshot retries once against v2.
	if _, err := database.UpdateAssistantView(ctx, conv, id, 2, json.RawMessage(`{"phase":"other"}`), now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	stale := *live // version 1 snapshot
	proj, err = ApplySettlement(ctx, database, &stale, settlement, now)
	if err != nil {
		t.Fatalf("conflict retry: %v", err)
	}
	if !proj.Replayed() || proj.Row().Version != 4 {
		t.Fatalf("projection = %+v, want replay write at v4", proj)
	}
	if n := feedCount(t, database, conv, id); n != 1 {
		t.Fatalf("feed rows = %d, want still 1", n)
	}

	// Business already committed and the winner's view equals the settlement: read-only replay, no extra write.
	if _, err := database.UpdateAssistantView(ctx, conv, id, 4, json.RawMessage(`{"phase":"done","sets":[3]}`), now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	stale = db.AssistantViewRow{ID: id, Conversation: conv, Version: 1}
	proj, err = ApplySettlement(ctx, database, &stale, settlement, now)
	if err != nil {
		t.Fatalf("replay apply: %v", err)
	}
	if !proj.Replayed() || proj.Row().Version != 5 {
		t.Fatalf("replay projection = %+v", proj)
	}
	if n := feedCount(t, database, conv, id); n != 1 {
		t.Fatalf("feed rows = %d, want 1", n)
	}
}

// TestApplySettlementPostgresBlockCardIsNotLive: an immutable transcript block cannot be CAS-updated; the host maps
// the missing live row to ErrCardNotLive rather than creating a second card.
func TestApplySettlementPostgresBlockCardIsNotLive(t *testing.T) {
	database := openCardDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	conv, key := "conv-block", "block-key-1"
	err := database.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO assistant_view_blocks
			(conversation,key,machine_id,item_id,block_index,view,created_at)
			VALUES($1,$2,'mac','item-1',0,$3::jsonb,$4)`, conv, key, `{"phase":"old"}`, now)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	row := &db.AssistantViewRow{ID: key, Conversation: conv, Version: 1}
	_, err = ApplySettlement(ctx, database, row, healthSettlement(`{"phase":"done"}`, now), now)
	if err == nil || err != ErrCardNotLive {
		t.Fatalf("err = %v, want ErrCardNotLive", err)
	}
}

func healthSettlement(view string, at time.Time) healthhost.CardSettlement {
	return healthhost.NewCardSettlement("done", "save", "cmd-1",
		at.Format(time.RFC3339), 0, json.RawMessage(view))
}
