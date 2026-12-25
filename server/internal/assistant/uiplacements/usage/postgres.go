// Package usage keeps daily counts separate from the layout and its revision.
//
//persona:layer application
package usage

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

// Database is the Manager transaction port. The Manager supplies the pool role.
type Database interface {
	Transaction(context.Context, func(pgx.Tx) error) error
}

var ErrStale = errors.New("placement usage policy changed")

const predicate = "hub_scope=$1 AND manager_id=$2 AND owner_kind=$3"

func ownerArgs(o w.UIPlacementOwnerRef) []any {
	return []any{o.HubScope, o.ManagerID.String(), string(o.Kind)}
}

// Policy returns the default without requiring a write on first read.
func Policy(ctx context.Context, db Database, owner w.UIPlacementOwnerRef) (w.UIPlacementUsagePolicy, error) {
	p := w.UIPlacementUsagePolicy{Owner: owner}
	err := db.Transaction(ctx, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, "SELECT enabled, generation FROM ui_placement_usage_control WHERE "+predicate, ownerArgs(owner)...).Scan(&p.Enabled, &p.Generation)
		if errors.Is(err, pgx.ErrNoRows) {
			p.Enabled = true
			p.Generation = 1
			return nil
		}
		return err
	})
	return p, err
}

// lockPolicy serializes first use and ensures a clear cannot race an increment.
func lockPolicy(ctx context.Context, tx pgx.Tx, owner w.UIPlacementOwnerRef, generation int) (w.UIPlacementUsagePolicy, error) {
	p := w.UIPlacementUsagePolicy{Owner: owner}
	args := ownerArgs(owner)
	if _, err := tx.Exec(ctx, "INSERT INTO ui_placement_usage_control (hub_scope,manager_id,owner_kind) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING", args...); err != nil {
		return p, err
	}
	err := tx.QueryRow(ctx, "SELECT enabled,generation FROM ui_placement_usage_control WHERE "+predicate+" FOR UPDATE", args...).Scan(&p.Enabled, &p.Generation)
	if err == nil && generation != p.Generation {
		err = ErrStale
	}
	return p, err
}

// Change either clears history while retaining the switch or sets the switch.
// Both operations invalidate delayed batches, even across a disable and re-enable.
func Change(ctx context.Context, db Database, request w.UIPlacementUsagePolicy, clear bool) (w.UIPlacementUsagePolicy, error) {
	var result w.UIPlacementUsagePolicy
	err := db.Transaction(ctx, func(tx pgx.Tx) error {
		p, err := lockPolicy(ctx, tx, request.Owner, request.Generation)
		if err != nil {
			return err
		}
		args := ownerArgs(p.Owner)
		if clear {
			if _, err = tx.Exec(ctx, "DELETE FROM ui_placement_usage_daily WHERE "+predicate, args...); err != nil {
				return err
			}
		} else {
			p.Enabled = request.Enabled
		}
		err = tx.QueryRow(ctx, "UPDATE ui_placement_usage_control SET enabled=$4,generation=generation+1 WHERE "+predicate+" RETURNING generation", append(args, p.Enabled)...).Scan(&p.Generation)
		result = p
		return err
	})
	return result, err
}

const accumulate = `
INSERT INTO ui_placement_usage_daily
    (hub_scope,manager_id,owner_kind,day,scope,region_id,entry_id,uses_direct,uses_overflow)
SELECT $1,$2,$3,day,scope,region_id,id,sum(direct),sum(overflow)
FROM jsonb_to_recordset($4::jsonb)
    AS b(day date,scope text,region_id text,id text,direct integer,overflow integer)
GROUP BY day,scope,region_id,id ORDER BY day,scope,region_id,id
ON CONFLICT (hub_scope,manager_id,owner_kind,day,scope,region_id,entry_id)
DO UPDATE SET uses_direct=ui_placement_usage_daily.uses_direct+excluded.uses_direct,
              uses_overflow=ui_placement_usage_daily.uses_overflow+excluded.uses_overflow`

// Record adds one catalog-checked batch. An ambiguous commit must never be retried.
func Record(ctx context.Context, db Database, batch w.UIPlacementUsageBatch) error {
	raw, err := json.Marshal(batch.Buckets)
	if err != nil {
		return err
	}
	return db.Transaction(ctx, func(tx pgx.Tx) error {
		p, err := lockPolicy(ctx, tx, batch.Owner, batch.Generation)
		if err != nil {
			return err
		}
		if !p.Enabled {
			return ErrStale
		}
		_, err = tx.Exec(ctx, accumulate, append(ownerArgs(p.Owner), raw)...)
		return err
	})
}

// Retain runs on the background pool at startup and daily, even when collection is off.
func Retain(ctx context.Context, manager string, store func() any) {
	ticker := time.NewTicker(24 * time.Hour)
	defer ticker.Stop()
	run := func() {
		if db, ok := store().(Database); ok {
			work, cancel := context.WithTimeout(ctx, 3*time.Second)
			_ = DeleteExpired(work, db, manager, time.Now().UTC())
			cancel()
		}
	}
	run()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			run()
		}
	}
}

// DeleteExpired drops daily rows older than the 90-date retention window for one Manager.
// The boundary is day < now-89d, which keeps today and the previous 89 UTC dates.
func DeleteExpired(ctx context.Context, db Database, manager string, now time.Time) error {
	return db.Transaction(ctx, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "DELETE FROM ui_placement_usage_daily WHERE manager_id=$1 AND day < $2::date",
			manager, now.AddDate(0, 0, -89).Format(time.DateOnly))
		return err
	})
}
