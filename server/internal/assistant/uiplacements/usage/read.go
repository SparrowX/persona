package usage

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	w "github.com/nwverse/persona/server/internal/assistantwire"
)

// Position orders rows by identity, independently of changes to their totals. It is a value
// object: its fields stay unexported so the application package carries no exported-field
// record (the domain layer ratchet counts those); callers build it with NewPosition and read
// it through its accessors.
type Position struct {
	region w.UIPlacementRegionID
	id     w.UIPlacementID
}

// NewPosition builds a keyset position.
func NewPosition(region w.UIPlacementRegionID, id w.UIPlacementID) Position {
	return Position{region: region, id: id}
}

// Region is the placement region.
func (p Position) Region() w.UIPlacementRegionID { return p.region }

// ID is the entry id within the region.
func (p Position) ID() w.UIPlacementID { return p.id }

// Total is one entry's observed aggregate counts.
type Total struct {
	position Position
	direct   int64
	overflow int64
}

// NewTotal builds an aggregate row.
func NewTotal(position Position, direct, overflow int64) Total {
	return Total{position: position, direct: direct, overflow: overflow}
}

// Position is the row identity.
func (t Total) Position() Position { return t.position }

// ID is the entry id.
func (t Total) ID() w.UIPlacementID { return t.position.id }

// Region is the entry region.
func (t Total) Region() w.UIPlacementRegionID { return t.position.region }

// Direct counts direct activations.
func (t Total) Direct() int64 { return t.direct }

// Overflow counts overflow activations.
func (t Total) Overflow() int64 { return t.overflow }

// Sum is direct plus overflow.
func (t Total) Sum() int64 { return t.direct + t.overflow }

// Query is a bounded read request.
type Query struct {
	owner  w.UIPlacementOwnerKind
	scope  w.UIPlacementScope
	window string
	region w.UIPlacementRegionID
	after  *Position
}

// NewQuery builds a read query. An empty window means the default 30-day calendar window.
func NewQuery(owner w.UIPlacementOwnerKind, scope w.UIPlacementScope, window string, region w.UIPlacementRegionID, after *Position) Query {
	return Query{owner: owner, scope: scope, window: window, region: region, after: after}
}

// Owner is the owner kind the report is produced for.
func (q Query) Owner() w.UIPlacementOwnerKind { return q.owner }

// Scope is the Web or client scope filter.
func (q Query) Scope() w.UIPlacementScope { return q.scope }

// Window is the raw window selector ("", "7d" or "30d").
func (q Query) Window() string { return q.window }

// Region is the optional region filter.
func (q Query) Region() w.UIPlacementRegionID { return q.region }

// After is the keyset cursor position, when paging.
func (q Query) After() *Position { return q.after }

// Report is one page of observed aggregates plus its calendar metadata.
type Report struct {
	owner        w.UIPlacementOwnerKind
	scope        w.UIPlacementScope
	enabled      bool
	firstDay     string
	lastDay      string
	observedOnly bool
	rows         []Total
	next         *Position
}

// Owner is the report owner kind.
func (r Report) Owner() w.UIPlacementOwnerKind { return r.owner }

// Scope is the report scope.
func (r Report) Scope() w.UIPlacementScope { return r.scope }

// Enabled reports whether collection is currently enabled.
func (r Report) Enabled() bool { return r.enabled }

// FirstDay is the first UTC day covered.
func (r Report) FirstDay() string { return r.firstDay }

// LastDay is the last UTC day covered.
func (r Report) LastDay() string { return r.lastDay }

// ObservedOnly is always true: absent entries are not zeros.
func (r Report) ObservedOnly() bool { return r.observedOnly }

// Rows is the page of aggregate rows.
func (r Report) Rows() []Total { return r.rows }

// Next is the keyset position for the following page, nil on the last page.
func (r Report) Next() *Position { return r.next }

// NewReport builds a read report. It is used by the read path and by callers that project a
// page for encoding; production reads fill it inside Read.
func NewReport(owner w.UIPlacementOwnerKind, scope w.UIPlacementScope, enabled, observedOnly bool, firstDay, lastDay string, rows []Total, next *Position) Report {
	return Report{owner: owner, scope: scope, enabled: enabled, firstDay: firstDay, lastDay: lastDay, observedOnly: observedOnly, rows: rows, next: next}
}

const PageSize = 32

const dailyTotals = `
SELECT region_id,entry_id,sum(uses_direct)::bigint,sum(uses_overflow)::bigint
FROM ui_placement_usage_daily
WHERE ` + predicate + ` AND day BETWEEN $4::date AND $5::date AND scope=$6
    AND ($7::text='' OR region_id=$7)
    AND (region_id COLLATE "C",entry_id COLLATE "C") > ($8::text,$9::text)
GROUP BY region_id,entry_id
ORDER BY region_id COLLATE "C",entry_id COLLATE "C"`

// Read returns only observed current catalog entries. Absence cannot prove non-use.
// A shared lock keeps a concurrent clear or disable ordered with this read.
func Read(ctx context.Context, db Database, owner w.UIPlacementOwnerRef, q Query, allowed map[w.UIPlacementTarget]bool, now time.Time) (Report, error) {
	days := 30
	if q.window == "7d" {
		days = 7
	}
	now = now.UTC()
	first := now.AddDate(0, 0, 1-days)
	result := Report{owner: owner.Kind, scope: q.scope, enabled: true, firstDay: first.Format(time.DateOnly), lastDay: now.Format(time.DateOnly), observedOnly: true, rows: []Total{}}
	var after Position
	if q.after != nil {
		after = *q.after
	}
	err := db.Transaction(ctx, func(tx pgx.Tx) error {
		args := ownerArgs(owner)
		err := tx.QueryRow(ctx, "SELECT enabled FROM ui_placement_usage_control WHERE "+predicate+" FOR SHARE", args...).Scan(&result.enabled)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil || !result.enabled {
			return err
		}
		args = append(args, first, now, q.scope.String(), q.region.String(), after.region.String(), after.id.String())
		rows, err := tx.Query(ctx, dailyTotals, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var t Total
			if err := rows.Scan(&t.position.region, &t.position.id, &t.direct, &t.overflow); err != nil {
				return err
			}
			if !allowed[w.UIPlacementTarget{Scope: q.scope, RegionID: t.position.region, ID: t.position.id}] {
				continue
			}
			if len(result.rows) == PageSize {
				last := result.rows[PageSize-1].position
				result.next = &last
				break
			}
			result.rows = append(result.rows, t)
		}
		return rows.Err()
	})
	return result, err
}
