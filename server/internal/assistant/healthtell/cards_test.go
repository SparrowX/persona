package healthtell

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/healthhost"
)

type fakeCardStore struct {
	rows      map[string]*db.AssistantViewRow
	updates   []cardUpdate
	conflicts map[string][]conflictWinner
	notFound  bool
}

type conflictWinner struct {
	version int64
	view    json.RawMessage
}

type cardUpdate struct {
	conversation string
	id           string
	expected     int64
	view         json.RawMessage
	at           time.Time
}

func newFakeCardStore() *fakeCardStore {
	return &fakeCardStore{rows: map[string]*db.AssistantViewRow{}, conflicts: map[string][]conflictWinner{}}
}

func (f *fakeCardStore) seed(row *db.AssistantViewRow) {
	f.rows[row.ID] = row
}

func (f *fakeCardStore) AssistantCard(_ context.Context, _, key string) (*db.AssistantViewRow, error) {
	if f.notFound {
		return nil, db.ErrAssistantViewNotFound
	}
	row, ok := f.rows[key]
	if !ok {
		return nil, db.ErrAssistantViewNotFound
	}
	cp := *row
	return &cp, nil
}

func (f *fakeCardStore) UpdateAssistantView(_ context.Context, conversation, id string, expected int64, view json.RawMessage, at time.Time) (*db.AssistantViewRow, error) {
	f.updates = append(f.updates, cardUpdate{conversation: conversation, id: id, expected: expected, view: view, at: at})
	row := f.rows[id]
	if row == nil {
		return nil, db.ErrAssistantViewNotFound
	}
	// A stale expected version conflicts normally without mutating the row.
	if expected != row.Version {
		return nil, db.ErrAssistantViewVersion
	}
	// A scripted conflict simulates a concurrent writer committing between the fresh-version retry.
	if script := f.conflicts[id]; len(script) > 0 {
		winner := script[0]
		f.conflicts[id] = script[1:]
		row.Version = winner.version
		if winner.view != nil {
			row.View = winner.view
		}
		return nil, db.ErrAssistantViewVersion
	}
	row.View = append(json.RawMessage(nil), view...)
	row.Version++
	row.UpdatedAt = at
	out := *row
	return &out, nil
}

func settlementView(raw string) healthhost.CardSettlement {
	return healthhost.NewCardSettlement("done", "done", "cmd-1",
		"2026-12-25T10:00:00Z", 2, json.RawMessage(raw))
}

func TestApplySettlementHappyPath(t *testing.T) {
	store := newFakeCardStore()
	store.seed(&db.AssistantViewRow{ID: "card-1", Conversation: "conv-1", Version: 1, View: json.RawMessage(`{"v":1}`)})
	now := time.Date(2026, 12, 25, 11, 0, 0, 0, time.UTC)

	proj, err := ApplySettlement(context.Background(), store, store.rows["card-1"], settlementView(`{"v":2}`), now)
	if err != nil {
		t.Fatal(err)
	}
	if proj == nil || proj.Replayed() {
		t.Fatalf("projection = %+v, want fresh write", proj)
	}
	if proj.Row().Version != 2 {
		t.Fatalf("row version = %d, want 2", proj.Row().Version)
	}
	if got := string(proj.View()); got != `{"v":2}` {
		t.Fatalf("view = %s", got)
	}
	if len(store.updates) != 1 || store.updates[0].expected != 1 {
		t.Fatalf("updates = %+v", store.updates)
	}
	// Plugin settlement timestamp wins over the host clock when parseable.
	if !store.updates[0].at.Equal(time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("update at = %v", store.updates[0].at)
	}
}

func TestApplySettlementSkipsNilInputs(t *testing.T) {
	store := newFakeCardStore()
	proj, err := ApplySettlement(context.Background(), store, nil, settlementView(`{}`), time.Now())
	if err != nil || proj != nil {
		t.Fatalf("nil row: proj=%v err=%v", proj, err)
	}
	row := &db.AssistantViewRow{ID: "c", Conversation: "x", Version: 1}
	proj, err = ApplySettlement(context.Background(), store, row, healthhost.CardSettlement{}, time.Now())
	if err != nil || proj != nil {
		t.Fatalf("empty view: proj=%v err=%v", proj, err)
	}
	if len(store.updates) != 0 {
		t.Fatalf("must not write without a view: %+v", store.updates)
	}
}

func TestApplySettlementReplayRecognizesCurrentView(t *testing.T) {
	store := newFakeCardStore()
	// The plugin committed the settlement and another writer already projected it: the CAS loses, but the stored
	// view equals the settlement. Reconcile by reading only; the plugin is never called again by this function.
	store.seed(&db.AssistantViewRow{ID: "card-1", Conversation: "conv-1", Version: 3, View: json.RawMessage(`{"v":2,"done":true}`)})
	row := &db.AssistantViewRow{ID: "card-1", Conversation: "conv-1", Version: 2}

	proj, err := ApplySettlement(context.Background(), store, row, settlementView(`{"done":true,"v":2}`), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if proj == nil || !proj.Replayed() {
		t.Fatalf("projection = %+v, want replay", proj)
	}
	if proj.Row().Version != 3 {
		t.Fatalf("replayed row version = %d", proj.Row().Version)
	}
	if len(store.updates) != 1 {
		t.Fatalf("a projection match must not write: %+v", store.updates)
	}
}

func TestApplySettlementRetriesOnceOnConflict(t *testing.T) {
	store := newFakeCardStore()
	// Winner advanced the version but carries an older/different projection; the host retries the projection write
	// once against the fresh version.
	store.seed(&db.AssistantViewRow{ID: "card-1", Conversation: "conv-1", Version: 3, View: json.RawMessage(`{"v":1}`)})
	row := &db.AssistantViewRow{ID: "card-1", Conversation: "conv-1", Version: 2}

	proj, err := ApplySettlement(context.Background(), store, row, settlementView(`{"v":2}`), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if proj == nil || !proj.Replayed() || proj.Row().Version != 4 {
		t.Fatalf("projection = %+v, want replayed write at version 4", proj)
	}
	if len(store.updates) != 2 {
		t.Fatalf("expected CAS attempt then one retry, got %d updates", len(store.updates))
	}
	if store.updates[1].expected != 3 {
		t.Fatalf("retry expected = %d, want fresh version 3", store.updates[1].expected)
	}
	if string(store.rows["card-1"].View) != `{"v":2}` {
		t.Fatalf("stored view = %s", store.rows["card-1"].View)
	}
}

func TestApplySettlementSecondConflictReReads(t *testing.T) {
	store := newFakeCardStore()
	store.seed(&db.AssistantViewRow{ID: "card-1", Conversation: "conv-1", Version: 3, View: json.RawMessage(`{"v":1}`)})
	// The retry conflicts too; the winner's commit carries the settled projection, which the final read recognizes.
	store.conflicts["card-1"] = []conflictWinner{{version: 4, view: json.RawMessage(`{"v":2}`)}}
	row := &db.AssistantViewRow{ID: "card-1", Conversation: "conv-1", Version: 2}

	proj, err := ApplySettlement(context.Background(), store, row, settlementView(`{"v":2}`), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if proj == nil || !proj.Replayed() || proj.Row().Version != 4 {
		t.Fatalf("projection = %+v, want replay at version 4", proj)
	}
	if len(store.updates) != 2 {
		t.Fatalf("expected two CAS attempts, got %d", len(store.updates))
	}
}

func TestApplySettlementNotFoundIsNotLive(t *testing.T) {
	store := newFakeCardStore()
	row := &db.AssistantViewRow{ID: "gone", Conversation: "conv-1", Version: 1}
	_, err := ApplySettlement(context.Background(), store, row, settlementView(`{}`), time.Now())
	if !errors.Is(err, ErrCardNotLive) {
		t.Fatalf("err = %v, want ErrCardNotLive", err)
	}
}

func TestApplySettlementReadFailureAfterConflict(t *testing.T) {
	store := newFakeCardStore()
	store.seed(&db.AssistantViewRow{ID: "card-1", Conversation: "conv-1", Version: 3})
	store.notFound = true
	_, err := ApplySettlement(context.Background(), store,
		&db.AssistantViewRow{ID: "card-1", Conversation: "conv-1", Version: 2}, settlementView(`{}`), time.Now())
	if !errors.Is(err, db.ErrAssistantViewNotFound) {
		t.Fatalf("err = %v, want read failure propagated", err)
	}
}

func TestApplySettlementVersionBackwards(t *testing.T) {
	store := newFakeCardStore()
	// The live row is older than the caller's snapshot: do not overwrite backwards; surface the conflict.
	store.seed(&db.AssistantViewRow{ID: "card-1", Conversation: "conv-1", Version: 1, View: json.RawMessage(`{}`)})
	row := &db.AssistantViewRow{ID: "card-1", Conversation: "conv-1", Version: 5}
	_, err := ApplySettlement(context.Background(), store, row, settlementView(`{"v":2}`), time.Now())
	if !errors.Is(err, db.ErrAssistantViewVersion) {
		t.Fatalf("err = %v, want version conflict", err)
	}
}

func TestApplySettlementCompactJSON(t *testing.T) {
	raw := json.RawMessage(`{ "b": 1, "a": [ 2, 3 ] }`)
	got := compactJSON(raw)
	if string(got) != `{"a":[2,3],"b":1}` {
		t.Fatalf("compact = %s", got)
	}
	if !jsonEqual(json.RawMessage(`{"a":[2,3],"b":1}`), raw) {
		t.Fatal("jsonEqual must compare semantically")
	}
	if jsonEqual(json.RawMessage(`{"a":[2]}`), raw) {
		t.Fatal("different views must not be equal")
	}
}
