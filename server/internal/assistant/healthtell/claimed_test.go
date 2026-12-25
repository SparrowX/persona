package healthtell

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// claimedHost wraps the existing fake with the Host-side Health disabled gate used by the claimed plugin path.
type claimedHost struct {
	*fakeHost
	disabled bool
}

func (h *claimedHost) HealthDisabled() bool { return h.disabled }

func newClaimed(t *testing.T, disabled bool) (*Component, *claimedHost, *tellStore) {
	t.Helper()
	c, h, st := newFake(t)
	ch := &claimedHost{fakeHost: h, disabled: disabled}
	c.host = ch
	return c, ch, st
}

func (st *tellStore) HealthTellByID(_ context.Context, id string) (db.HealthTell, bool, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, r := range st.rows {
		if r.ID == id {
			return r, true, nil
		}
	}
	return db.HealthTell{}, false, nil
}

func (st *tellStore) HealthTellByClientID(_ context.Context, clientID string) (db.HealthTell, bool, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	for _, r := range st.rows {
		if r.ClientID == clientID {
			return r, true, nil
		}
	}
	return db.HealthTell{}, false, nil
}

func TestDeliverClaimedDisabledWritesNothing(t *testing.T) {
	c, h, st := newClaimed(t, true)

	d, err := c.DeliverClaimed(context.Background(), "tell-1", "hello", "health-tell:tell-1")
	if !errors.Is(err, ErrHealthDisabled) || !d.disabled {
		t.Fatalf("delivery = %+v err=%v, want disabled", d, err)
	}
	if len(st.rows) != 0 || len(h.sent)+len(h.starts) != 0 {
		t.Fatalf("disabled delivery wrote row or sent: rows=%+v sent=%v starts=%v", st.rows, h.sent, h.starts)
	}
}

func TestDeliverClaimedEnabledDeliversOnceAndReplaysFromLedger(t *testing.T) {
	c, h, st := newClaimed(t, false)
	ctx := context.Background()

	d, err := c.DeliverClaimed(ctx, "tell-1", "hello health", "health-tell:tell-1")
	if err != nil || !d.accepted {
		t.Fatalf("first delivery = %+v err=%v", d, err)
	}
	if d.deliveryID != "health-tell:tell-1" || d.sessionID == "" || d.machineID != "mac" {
		t.Fatalf("delivery identity = %+v", d)
	}
	if len(h.starts) != 1 || len(h.sent) != 0 {
		t.Fatalf("want one new-session start, got starts=%v sent=%v", h.starts, h.sent)
	}
	row := st.only(t)
	if row.Status != assistantwire.HealthTellDelivered || row.Source != "claimed" {
		t.Fatalf("ledger row = %+v", row)
	}

	// The plugin retries after a lost acknowledgement: the terminal ledger answers without a second start/send.
	d2, err := c.DeliverClaimed(ctx, "tell-1", "hello health", "health-tell:tell-1")
	if err != nil || !d2.accepted {
		t.Fatalf("replay = %+v err=%v", d2, err)
	}
	if len(h.starts) != 1 {
		t.Fatalf("duplicate delivery started another session: %v", h.starts)
	}
}

func TestClaimedReceiptLookup(t *testing.T) {
	c, _, st := newClaimed(t, false)
	ctx := context.Background()
	key := "health-tell:tell-receipt"

	found, id, accepted, at, err := c.ClaimedReceipt(ctx, key)
	if err != nil || found || id != "" || accepted || !at.IsZero() {
		t.Fatalf("missing receipt = found=%v id=%q accepted=%v at=%v err=%v", found, id, accepted, at, err)
	}

	if _, err := c.DeliverClaimed(ctx, "tell-receipt", "receipt me", key); err != nil {
		t.Fatal(err)
	}
	found, id, accepted, at, err = c.ClaimedReceipt(ctx, key)
	if err != nil || !found || !accepted || id != key || at.IsZero() {
		t.Fatalf("delivered receipt = found=%v id=%q accepted=%v at=%v err=%v", found, id, accepted, at, err)
	}

	// A received-but-unconfirmed row is not a delivered receipt: the plugin must not treat it as executed.
	st.mu.Lock()
	st.rows = append(st.rows, db.HealthTell{
		ID: "tell-unknown", ClientID: "health-tell:unknown", Status: assistantwire.HealthTellReceived,
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	})
	st.mu.Unlock()
	found, _, accepted, _, err = c.ClaimedReceipt(ctx, "health-tell:unknown")
	if err != nil || found || accepted {
		t.Fatalf("uncertain receipt = found=%v accepted=%v err=%v", found, accepted, err)
	}
}

func TestDeliverClaimedTerminalFailureIsNeverRetried(t *testing.T) {
	c, h, st := newClaimed(t, false)
	st.mu.Lock()
	st.rows = append(st.rows, db.HealthTell{
		ID: "tell-dead", ClientID: "health-tell:dead", Status: assistantwire.HealthTellFailed,
		CreatedAt: time.Now(), UpdatedAt: time.Now(), Error: "attempts exhausted",
	})
	st.mu.Unlock()

	d, err := c.DeliverClaimed(context.Background(), "tell-dead", "dead", "health-tell:dead")
	if err != nil || d.accepted || d.unknown {
		t.Fatalf("failed ledger = %+v err=%v", d, err)
	}
	if len(h.starts)+len(h.sent) != 0 {
		t.Fatalf("terminal failure must not be re-enqueued: starts=%v sent=%v", h.starts, h.sent)
	}
}

func TestDeliverClaimedUncertainSendDoesNotDuplicateWithinThrottle(t *testing.T) {
	c, h, st := newClaimed(t, false)
	// Pin an open Health training chat so delivery takes the SendText path instead of starting a new session.
	ctx := context.Background()
	day := time.Now().In(h.Location(ctx)).Format("2006-01-02")
	c.KeepTrainingChat(ctx, day, assistantwire.SessionRef{MachineID: "mac", SessionID: "pinned-1"}, false)
	h.open["mac/pinned-1"] = true
	h.sendErr = errors.New("node write uncertain")

	d, err := c.DeliverClaimed(ctx, "tell-uncertain", "maybe sent", "health-tell:uncertain")
	if err != nil || d.accepted || !d.unknown {
		t.Fatalf("first uncertain delivery = %+v err=%v", d, err)
	}
	if len(h.starts) != 0 || len(h.sent) != 1 {
		t.Fatalf("expected one pinned-session send, starts=%v sent=%v", h.starts, h.sent)
	}

	// Retry immediately: the throttle and the same client message id prevent a duplicate while the receipt is unknown.
	d2, err := c.DeliverClaimed(ctx, "tell-uncertain", "maybe sent", "health-tell:uncertain")
	if err != nil || d2.accepted || !d2.unknown {
		t.Fatalf("second uncertain delivery = %+v err=%v", d2, err)
	}
	if len(h.sent) != 1 {
		t.Fatalf("duplicate send before retry window: %v", h.sent)
	}
	row := st.only(t)
	if row.Status != assistantwire.HealthTellReceived || row.Attempts != 1 {
		t.Fatalf("row = %+v", row)
	}
}

func TestDeliverClaimedAdmissionEnclosesSendAndResult(t *testing.T) {
	c, h, base := newFake(t)
	st := &drainTellStore{tellStore: base}
	h.SetStore(st)
	c.host = &claimedHost{fakeHost: h}

	if _, err := c.DeliverClaimed(context.Background(), "tell-admit", "admit", "health-tell:admit"); err != nil {
		t.Fatal(err)
	}
	// The claimed entry admits the ledger insert; the shared delivery path admits send+result. Both leases release
	// only after their deferred sections, and the result write runs while neither is released.
	if st.begins != 2 || st.dones != 2 || st.doneBeforeResult {
		t.Fatalf("admission begins=%d dones=%d doneBeforeResult=%v", st.begins, st.dones, st.doneBeforeResult)
	}
	if got := base.only(t).Status; got != assistantwire.HealthTellDelivered {
		t.Fatalf("status = %q", got)
	}
}

func TestClaimedRoundDisabledThenEnabledPreservesOrder(t *testing.T) {
	c, ch, st := newClaimed(t, true)
	ctx := context.Background()
	for _, id := range []string{"tell-a", "tell-b"} {
		_, _, err := st.InsertHealthTell(ctx, db.HealthTell{
			ID: id, ClientID: "health-tell:" + id, Text: id, Source: "claimed",
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	if c.healthTellRound(ctx, st) {
		t.Fatal("disabled gate must not advance the round")
	}
	if len(ch.sent)+len(ch.starts) != 0 {
		t.Fatalf("disabled round sent: starts=%v sent=%v", ch.starts, ch.sent)
	}

	ch.disabled = false
	c.healthTellRound(ctx, st)
	if len(ch.starts) != 2 {
		t.Fatalf("enabled round starts = %d (%v), want 2 in order", len(ch.starts), ch.starts)
	}
	if ch.starts[0].Text != "tell-a" || ch.starts[1].Text != "tell-b" {
		t.Fatalf("delivery order = %q, %q", ch.starts[0].Text, ch.starts[1].Text)
	}
	for _, id := range []string{"tell-a", "tell-b"} {
		row, ok, err := st.HealthTellByID(ctx, id)
		if err != nil || !ok || row.Status != assistantwire.HealthTellDelivered {
			t.Fatalf("%s row = %+v ok=%v err=%v", id, row, ok, err)
		}
	}
}
