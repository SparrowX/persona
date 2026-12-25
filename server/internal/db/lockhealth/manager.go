package lockhealth

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// LockReason classifies the hub's or manager's current lock waits from wire rows.
func LockReason(waiting int, rows []assistantwire.LockWaitView) string {
	waits := make([]Wait, 0, len(rows))
	for _, row := range rows {
		waits = append(waits, Wait{Age: time.Duration(row.AgeSeconds * float64(time.Second)), Query: row.Query})
	}
	return Reason(waiting, waits)
}

// HubReason returns the readiness reason for Hub-local lock waits, or "". Hub callers keep this
// separate from manager saturation so it cannot trigger a manager restart.
func HubReason(waiting int, rows []assistantwire.LockWaitView) string {
	if reason := LockReason(waiting, rows); reason != "" {
		return "hub_" + reason
	}
	return ""
}

// LockWaitViews converts database lock-wait rows for the deep-health response and classifier.
func LockWaitViews(rows []db.LockWait) []assistantwire.LockWaitView {
	out := make([]assistantwire.LockWaitView, 0, len(rows))
	for _, row := range rows {
		out = append(out, assistantwire.LockWaitView{
			PID: row.PID, Application: row.Application, AgeSeconds: row.Age.Seconds(),
			WaitEvent: row.WaitEvent, Query: row.Query,
		})
	}
	return out
}

// PoolStatViews converts the pools' statistics for the deep-health response.
func PoolStatViews(pools []db.PoolStat) []assistantwire.PoolStatView {
	var out []assistantwire.PoolStatView
	for _, p := range pools {
		out = append(out, assistantwire.PoolStatView{
			Role: assistantwire.PoolRole(p.Role), Application: p.Application,
			MaxConns: p.MaxConns, Total: p.Total, Acquired: p.Acquired, Idle: p.Idle, Waiting: p.Waiting,
			Saturated: p.MaxConns > 0 && p.Acquired >= p.MaxConns && p.Waiting > 0,
		})
	}
	return out
}
