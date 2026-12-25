package db

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/devicewire"
)

// RecordModelInput keeps model evidence independently of the transport receipt
// and of legacy session.echo updates. Reports may arrive out of order:
// a read is final, and only a read replaces a cancellation.
func (d *DB) RecordModelInput(ctx context.Context, machine string, proof devicewire.ModelInputReport) error {
	return d.fencedWrite(ctx, "sent_messages", func(ctx context.Context, q writerFenceQuerier) error {
		_, err := q.Exec(ctx, `UPDATE sent_messages SET model_input = $3, model_input_line = $4
			WHERE machine_id = $1 AND client_msg_id = $2 AND model_input <> $3
			AND model_input <> 'read' AND (model_input <> 'cancelled' OR $3 = 'read')`,
			machine, proof.ClientMsgID, proof.State, proof.ModelLine)
		return err
	})
}

func (d *DB) MessageModelInput(ctx context.Context, machine, session, id string) (devicewire.ModelInputState, error) {
	var state devicewire.ModelInputState
	err := d.pool.QueryRow(ctx, `SELECT model_input FROM sent_messages
		WHERE machine_id = $1 AND session_id = $2 AND client_msg_id = $3`, machine, session, id).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && state == "" {
		return devicewire.ModelInputUnconfirmed, nil
	}
	return state, err
}
