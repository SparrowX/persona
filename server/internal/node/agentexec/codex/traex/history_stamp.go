package traex

import (
	"context"
	"encoding/json"
	"sync"
)

type historyRevisionCache struct {
	stamp    string
	byThread map[string]string
}

var historyRevisions = struct {
	sync.Mutex
	byDB map[string]historyRevisionCache
}{byDB: map[string]historyRevisionCache{}}

// HistoryStamp reads all threads' small projection markers once per DB/WAL change, including changes to active turn
// state. A missing revision or failed read keeps the whole database stamp so older schemas still refresh their history.
func HistoryStamp(db, thread, stamp string, query func(ctx context.Context, db, query string, into any) error) string {
	historyRevisions.Lock()
	defer historyRevisions.Unlock()
	c, ok := historyRevisions.byDB[db]
	if !ok || c.stamp != stamp {
		c = historyRevisionCache{stamp: stamp, byThread: map[string]string{}}
		var rows []struct {
			ThreadID           string  `json:"thread_id"`
			NextRolloutOrdinal *int64  `json:"next_rollout_ordinal"`
			ActiveTurnID       *string `json:"active_turn_id"`
		}
		if err := query(context.Background(), db,
			`SELECT thread_id, next_rollout_ordinal, active_turn_id FROM thread_history_projection_state`, &rows); err == nil {
			for _, row := range rows {
				if row.ThreadID == "" || row.NextRolloutOrdinal == nil || *row.NextRolloutOrdinal < 0 {
					continue
				}
				// Include active state even when the ordinal has not advanced, without reading projection context.
				if revision, err := json.Marshal(row); err == nil {
					c.byThread[row.ThreadID] = "projection:" + db + ":" + string(revision)
				}
			}
		}
		historyRevisions.byDB[db] = c
	}
	if revision, ok := c.byThread[thread]; ok {
		return revision
	}
	return stamp
}
