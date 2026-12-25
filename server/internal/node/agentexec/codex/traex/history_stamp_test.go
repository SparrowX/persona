package traex

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
)

func TestHistoryStampCachesAndTracksActiveTurnChanges(t *testing.T) {
	db := filepath.Join(t.TempDir(), "thread_history_1.sqlite")
	queries := 0
	var payload string
	var queryErr error
	query := func(_ context.Context, _ string, _ string, into any) error {
		queries++
		if queryErr != nil {
			return queryErr
		}
		return json.Unmarshal([]byte(payload), into)
	}

	payload = `[{"thread_id":"t-a","next_rollout_ordinal":3,"active_turn_id":"turn-1"},{"thread_id":"t-b","next_rollout_ordinal":5,"active_turn_id":null},{"thread_id":"t-bad","next_rollout_ordinal":-1,"active_turn_id":null}]`
	sA1 := HistoryStamp(db, "t-a", "stamp-1", query)
	sB1 := HistoryStamp(db, "t-b", "stamp-1", query)
	if queries != 1 {
		t.Fatalf("same DB stamp ran %d queries, want 1", queries)
	}
	if sA1 == "stamp-1" || sB1 == "stamp-1" || sA1 == sB1 {
		t.Fatalf("unexpected projection stamps: a=%q b=%q", sA1, sB1)
	}
	// Missing or invalid ordinal falls back to whole-DB stamp without requerying.
	if got := HistoryStamp(db, "t-missing", "stamp-1", query); got != "stamp-1" {
		t.Fatalf("missing thread stamp = %q, want whole-DB stamp", got)
	}
	if got := HistoryStamp(db, "t-bad", "stamp-1", query); got != "stamp-1" {
		t.Fatalf("negative ordinal stamp = %q, want whole-DB stamp", got)
	}
	if queries != 1 {
		t.Fatalf("fallback lookups re-queried DB: %d", queries)
	}

	// Completing the active turn without advancing ordinal still changes t-a's stamp while leaving t-b identical.
	payload = `[{"thread_id":"t-a","next_rollout_ordinal":3,"active_turn_id":null},{"thread_id":"t-b","next_rollout_ordinal":5,"active_turn_id":null}]`
	sA2 := HistoryStamp(db, "t-a", "stamp-2", query)
	sB2 := HistoryStamp(db, "t-b", "stamp-2", query)
	if queries != 2 {
		t.Fatalf("changed DB stamp ran %d queries, want 2", queries)
	}
	if sA2 == sA1 {
		t.Fatalf("clearing active_turn_id did not change t-a stamp: %q", sA2)
	}
	if sB2 != sB1 {
		t.Fatalf("unrelated DB write changed t-b stamp: %q -> %q", sB1, sB2)
	}

	// Failed query caches fallback to whole-DB stamp until the DB stamp changes again.
	queryErr = errors.New("no such table")
	if got := HistoryStamp(db, "t-a", "stamp-3", query); got != "stamp-3" {
		t.Fatalf("query error stamp = %q, want whole-DB stamp", got)
	}
	if got := HistoryStamp(db, "t-b", "stamp-3", query); got != "stamp-3" {
		t.Fatalf("cached query error stamp = %q, want whole-DB stamp", got)
	}
	if queries != 3 {
		t.Fatalf("cached failed read ran %d queries, want 3", queries)
	}
}
