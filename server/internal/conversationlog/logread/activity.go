package logread

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// ActivityQuerier is the read-only transaction used by LatestItemTimestamps.
type ActivityQuerier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

// LatestItemTimestamps returns the top-level string ts of each physical key's latest conversation item. Keys are
// deduplicated before one LATERAL batch; a missing key or a latest row without a usable JSON ts maps to nil, and no
// earlier row is consulted.
func LatestItemTimestamps(ctx context.Context, q ActivityQuerier, keys [][2]string) (map[[2]string]*string, error) {
	unique := make([][2]string, 0, len(keys))
	seen := make(map[[2]string]struct{}, len(keys))
	for _, key := range keys {
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		unique = append(unique, key)
	}
	timestamps := map[[2]string]*string{}
	if len(unique) == 0 {
		return timestamps, nil
	}
	machines := make([]string, len(unique))
	sessions := make([]string, len(unique))
	for i, key := range unique {
		machines[i], sessions[i] = key[0], key[1]
	}
	rows, err := q.Query(ctx, `SELECT k.machine_id,k.session_id,item.ts
	FROM unnest($1::text[],$2::text[]) AS k(machine_id,session_id)
	LEFT JOIN LATERAL (
		SELECT CASE
			WHEN jsonb_typeof(p.doc)='object' THEN
				CASE WHEN jsonb_typeof(p.doc->'ts')='string' THEN p.doc->>'ts' END
		END AS ts
		FROM (
			SELECT CASE WHEN pg_input_is_valid(v.txt,'jsonb') THEN v.txt::jsonb END AS doc
			FROM (
				SELECT convert_from(ci.payload,'UTF8') AS txt
				FROM conversation_items ci
				WHERE ci.machine_id=k.machine_id AND ci.session_id=k.session_id
				ORDER BY ci.seq DESC, ci.position DESC, ci.item_id DESC LIMIT 1
			) v
		) p
	) item ON true`, machines, sessions)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var machine, session string
		var ts *string
		if err = rows.Scan(&machine, &session, &ts); err != nil {
			rows.Close()
			return nil, err
		}
		timestamps[[2]string{machine, session}] = ts
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	return timestamps, nil
}
