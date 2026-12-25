package deliverytest

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

type signal struct {
	Todo, Kind, Key, Detail string
	Handoff                 bool
}

func readPending(t *testing.T, database *db.DB) map[string]signal {
	t.Helper()
	var state struct {
		Pending map[string]signal `json:"supervise_pending"`
	}
	if _, err := database.Setting(t.Context(), relayKey, &state); err != nil {
		t.Fatal(err)
	}
	return state.Pending
}

type Outbox struct {
	Decision      func(time.Time, string) bool
	Other         func(string, string) bool
	Restart, Wake func()
	Sent          func() []string
}

func CheckOutbox(t *testing.T, database *db.DB, task string, h Outbox) {
	t.Helper()
	first := time.Now().UTC().Add(-time.Minute)
	choices := []string{"route by train", "book the earlier time"}
	handback := func(i int) bool { return h.Decision(first.Add(time.Duration(i)*time.Second), choices[i]) }
	if !handback(0) {
		t.Fatal("first decision was not admitted")
	}
	slot := task + "|idle"
	oldKey := "undelivered|" + first.Format(time.RFC3339Nano)
	// Reproduce the old manager's generic idle slot with all original data intact.
	var relay map[string]json.RawMessage
	if _, err := database.Setting(t.Context(), relayKey, &relay); err != nil {
		t.Fatal(err)
	}
	var pending map[string]json.RawMessage
	if err := json.Unmarshal(relay["supervise_pending"], &pending); err != nil {
		t.Fatal(err)
	}
	from := slot + "@" + oldKey
	if len(pending[from]) == 0 {
		t.Fatal("first decision was not stored by original ask")
	}
	pending[slot] = pending[from]
	delete(pending, from)
	raw, err := json.Marshal(pending)
	if err != nil {
		t.Fatal(err)
	}
	relay["supervise_pending"] = raw
	if err := database.PutSetting(t.Context(), relayKey, relay); err != nil {
		t.Fatal(err)
	}
	h.Restart()
	const other = "replace the unavailable worker"
	if !h.Other("worker-replacement", other) || !handback(1) {
		t.Fatal("distinct handoffs were not admitted")
	}
	got := readPending(t, database)
	if got[slot].Key != "worker-replacement" || got[from].Key != oldKey || len(got) != 3 {
		t.Fatalf("outbox lost an independent handoff: %+v", got)
	}
	if !handback(0) {
		t.Fatal("pending decision was not recoverable")
	}
	for range 2 {
		h.Restart()
		h.Wake()
		if !handback(0) || !handback(1) {
			t.Fatal("restart could not confirm the original handoff")
		}
	}
	text := strings.Join(h.Sent(), "\n")
	for _, want := range append(choices, other) {
		if strings.Count(text, want) != 1 {
			t.Fatalf("expected exactly one %q in delivered digests: %s", want, text)
		}
	}
}
