package dbtest

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/db"
)

func openReadPathFixture(t *testing.T) (*db.DB, *pgx.Conn, context.Context) {
	t.Helper()
	base := os.Getenv(Env)
	if base == "" {
		t.Skip(Env + " not set")
	}
	ctx := context.Background()
	url, done, err := Own(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(done)
	d, err := db.Open(ctx, url, db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	if err := d.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return d, conn, ctx
}

func TestReadPathLogicalActivityBatchSemantics(t *testing.T) {
	d, conn, ctx := openReadPathFixture(t)
	adopt := func(machine, session string) {
		t.Helper()
		if err := d.AdoptConversation(ctx, machine, session, "seg-"+session, "claude", "h-"+session); err != nil {
			t.Fatal(err)
		}
	}
	historyAt := func(machine, session string, at time.Time) {
		t.Helper()
		if _, err := conn.Exec(ctx, `INSERT INTO conversation_histories(machine_id,session_id,history,tail_seq,updated_at)
			VALUES($1,$2,'h',2,$3)`, machine, session, at); err != nil {
			t.Fatal(err)
		}
	}
	item := func(machine, session, id string, seq int, payload string) {
		t.Helper()
		if _, err := conn.Exec(ctx, `INSERT INTO conversation_items(machine_id,session_id,item_id,seq,position,payload,complete,source_bytes)
			VALUES($1,$2,$3,$4,0,$5::bytea,true,length($5))`, machine, session, id, seq, []byte(payload)); err != nil {
			t.Fatal(err)
		}
	}

	fallbackEmpty := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	adopt("m-empty", "empty-tail")
	historyAt("m-empty", "empty-tail", fallbackEmpty)
	item("m-empty", "empty-tail", "i-1", 1, `{"ts":"2026-12-01T00:00:00Z"}`)
	item("m-empty", "empty-tail", "i-2", 2, `{"kind":"text"}`)

	fallbackInvalid := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	adopt("m-invalid", "invalid-ts")
	historyAt("m-invalid", "invalid-ts", fallbackInvalid)
	item("m-invalid", "invalid-ts", "i-1", 1, `{"ts":"not-a-time"}`)

	adopt("m-retired", "retired")
	historyAt("m-retired", "retired", time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC))
	item("m-retired", "retired", "i-root", 1, `{"ts":"2026-12-01T00:00:00Z"}`)
	retiredAt := time.Date(2026, 12, 10, 8, 30, 0, 0, time.UTC)
	historyAt("m-old", "old-segment", time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC))
	if _, err := conn.Exec(ctx, `INSERT INTO conversation_segments(id,logical_machine,logical_session,ordinal,machine_id,session_id,engine,source_history,seq_offset,state)
		VALUES('seg-old','m-retired','retired',2,'m-old','old-segment','claude','h-old',0,'retired')`); err != nil {
		t.Fatal(err)
	}
	item("m-old", "old-segment", "i-old", 1, `{"ts":"2026-12-10T08:30:00Z"}`)
	if _, err := conn.Exec(ctx, `INSERT INTO conversation_switches(logical_machine,logical_session,operation_id,expected_epoch,source_segment,request,phase)
		VALUES('m-retired','retired','op-open',1,'seg-retired','{}'::bytea,'preparing')`); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		machine, session string
		want             time.Time
	}{
		{"m-empty", "empty-tail", fallbackEmpty},
		{"m-invalid", "invalid-ts", fallbackInvalid},
		{"m-retired", "retired", retiredAt},
	}
	for _, tc := range cases {
		single, err := d.LogicalConversation(ctx, tc.machine, tc.session)
		if err != nil || single == nil {
			t.Fatalf("single %s: %v %v", tc.session, single, err)
		}
		if !single.UpdatedAt.Equal(tc.want) {
			t.Fatalf("single %s UpdatedAt = %v, want %v", tc.session, single.UpdatedAt, tc.want)
		}
	}
	all, err := d.LogicalConversations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	bySession := map[string]db.LogicalConversation{}
	for _, c := range all {
		bySession[c.SessionID] = c
	}
	for _, tc := range cases {
		c, ok := bySession[tc.session]
		if !ok || !c.UpdatedAt.Equal(tc.want) {
			t.Fatalf("bulk %s: ok=%v UpdatedAt=%v, want %v", tc.session, ok, c.UpdatedAt, tc.want)
		}
	}
	if bySession["retired"].Switch == nil || len(bySession["retired"].Segments) != 2 {
		t.Fatalf("bulk lost the unfinished switch or retired segment: %+v", bySession["retired"])
	}
	scoped, err := d.LogicalConversationsForSession(ctx, "retired")
	if err != nil || len(scoped) != 1 || !scoped[0].UpdatedAt.Equal(retiredAt) {
		t.Fatalf("session-scoped read = %+v, %v; want the retired root at %v", scoped, err, retiredAt)
	}
	writeRead, err := d.CheckConversationEpoch(ctx, "m-retired", "retired", 1)
	if err != nil || writeRead == nil {
		t.Fatalf("write-transaction read failed: %v", err)
	}
	if !writeRead.UpdatedAt.Equal(retiredAt) {
		t.Fatalf("write-transaction read UpdatedAt = %v, want %v", writeRead.UpdatedAt, retiredAt)
	}

	if _, err := conn.Exec(ctx, `UPDATE logical_conversations SET deleted_at=now() WHERE machine_id='m-retired' AND session_id='retired'`); err != nil {
		t.Fatal(err)
	}
	deleted, err := d.LogicalConversation(ctx, "m-retired", "retired")
	if err != nil || deleted == nil || !deleted.Deleted {
		t.Fatalf("single deleted read = %+v, %v; want Deleted=true", deleted, err)
	}
	all, err = d.LogicalConversations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range all {
		if c.SessionID == "retired" {
			t.Fatal("soft-deleted root entered the live list")
		}
	}
}

func TestReadPathDeletionLedgerDisplayMatch(t *testing.T) {
	d, conn, ctx := openReadPathFixture(t)
	if got, err := d.ConversationDeletions(ctx, "server", nil); err != nil || len(got) != 0 {
		t.Fatalf("empty input = %v, %v; want no query and no rows", got, err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := d.ConversationDeletions(canceled, "server", []string{"a"}); err == nil {
		t.Fatal("non-empty input did not propagate the query context error")
	}
	if got, err := d.ConversationDeletions(ctx, "server", []string{"a"}); err != nil || len(got) != 0 {
		t.Fatalf("missing ledger row = %v, %v; want empty result", got, err)
	}

	rowA := json.RawMessage(`{"machine_id":"server","session_id":"a","space":"health","at":"2026-12-24T10:00:00Z","hidden_segment":true,"unknown_field":"retained"}`)
	key := func(machine, session string) string {
		encoded, _ := json.Marshal([2]string{machine, session})
		return string(encoded)
	}
	ledger := map[string]json.RawMessage{
		key("server", "a"):       rowA,
		key("server", "null"):    json.RawMessage(`null`),
		key("other", "c"):        json.RawMessage(`{"machine_id":"other","session_id":"c","space":"qa"}`),
		key("server", "unknown"): json.RawMessage(`{"session_id":"unknown"}`),
	}
	raw, err := json.Marshal(ledger)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `INSERT INTO settings(key,value,updated_at) VALUES($1,$2::jsonb,now())
		ON CONFLICT(key) DO UPDATE SET value=EXCLUDED.value`, db.ConversationDeletionsKey, raw); err != nil {
		t.Fatal(err)
	}

	got, err := d.ConversationDeletions(ctx, "server", []string{"a", "a", "null", "c", "missing"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got["a"] == nil {
		t.Fatalf("batch = %v; want only the exact non-null a member", got)
	}
	var decoded struct {
		Space   string    `json:"space"`
		At      time.Time `json:"at"`
		Hidden  bool      `json:"hidden_segment"`
		Unknown string    `json:"unknown_field"`
	}
	if err := json.Unmarshal(got["a"], &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Space != "health" || !decoded.Hidden || decoded.Unknown != "retained" || decoded.At.Year() != 2026 {
		t.Fatalf("decoded row lost display fields: %+v", decoded)
	}
	one, found, err := d.ConversationDeletion(ctx, "server", "a")
	if err != nil || !found || string(one) != string(got["a"]) {
		t.Fatalf("single read = %s, %v, %v; batch = %s", one, found, err, got["a"])
	}
	if deleted, err := d.ConversationDeletedID(ctx, "c"); err != nil || !deleted {
		t.Fatalf("cross-machine session ID guard changed: deleted=%v err=%v", deleted, err)
	}
	if err := d.AdoptConversation(ctx, "server", "a", "seg-write", "claude", "h-write"); !errors.Is(err, db.ErrConversationDeleted) {
		t.Fatalf("write availability = %v, want ErrConversationDeleted", err)
	}
}
