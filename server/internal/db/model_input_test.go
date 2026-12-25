package db

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// A read wins over a cancellation, and nothing replaces a read. Reports can arrive in any order.
func TestRecordModelInputTransitionsRealPostgres(t *testing.T) {
	d, ctx := open(t), context.Background()
	const none, read, unconfirmed, cancelled = devicewire.ModelInputState(""), devicewire.ModelInputRead, devicewire.ModelInputUnconfirmed, devicewire.ModelInputCancelled
	for _, tc := range []struct{ from, report, want devicewire.ModelInputState }{
		{none, unconfirmed, unconfirmed}, {none, cancelled, cancelled}, {none, read, read},
		{unconfirmed, cancelled, cancelled}, {unconfirmed, read, read},
		{cancelled, read, read}, {cancelled, unconfirmed, cancelled}, {cancelled, cancelled, cancelled},
		{read, cancelled, read}, {read, unconfirmed, read}, {read, read, read},
	} {
		id := string(tc.from) + "-" + string(tc.report)
		if _, err := d.pool.Exec(ctx, `INSERT INTO sent_messages (client_msg_id, machine_id, session_id, state) VALUES ($1, 'box', 's1', 'delivered')`, id); err != nil {
			t.Fatal(err)
		}
		line := ""
		for _, state := range []devicewire.ModelInputState{tc.from, tc.report} {
			if state == none {
				continue
			}
			proof := devicewire.ModelInputReport{ClientMsgID: wireids.ClientMsgID(id), State: state}
			if state == read {
				proof.ModelLine = "line of " + id
				line = proof.ModelLine
			}
			if err := d.RecordModelInput(ctx, "box", proof); err != nil {
				t.Fatal(err)
			}
		}
		got, err := d.MessageModelInput(ctx, "box", "s1", id)
		if err != nil {
			t.Fatal(err)
		}
		var gotLine string
		if err := d.pool.QueryRow(ctx, `SELECT model_input_line FROM sent_messages WHERE client_msg_id = $1`, id).Scan(&gotLine); err != nil {
			t.Fatal(err)
		}
		if got != tc.want || gotLine != line {
			t.Errorf("%q then %q = %q (line %q), want %q (line %q)", tc.from, tc.report, got, gotLine, tc.want, line)
		}
	}
}
