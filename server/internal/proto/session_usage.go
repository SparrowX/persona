package proto

import "github.com/nwverse/persona/server/internal/wireids"

// MethodSessionUsage is a read of explicitly linked sessions, independent of the machine's usage rollups.
const MethodSessionUsage = "usage.sessions"

// SessionUsageLimit bounds one node call. The manager splits larger reads.
const SessionUsageLimit = 200

type SessionUsageParams struct {
	SessionIDs []wireids.SessionID `json:"session_ids"`
}

// SessionUsage is a self-contained snapshot, unchanged by which other sessions were requested with it.
// An unavailable transcript is distinct from a readable transcript containing no requests.
type SessionUsage struct {
	SessionID wireids.SessionID `json:"session_id"`
	Agent     string            `json:"agent,omitempty"`
	Found     bool              `json:"found"`
	Rows      []SessionUsageRow `json:"rows,omitempty"`
}

// SessionUsageRow is one request. TokenUsage.ID is a stable digest of the parser's request key, empty
// when none is known. It lets the manager deduplicate a fork even after separate reads or across machines.
type SessionUsageRow struct {
	TokenUsage
	Day      string `json:"day,omitempty"`      // UTC
	Subagent string `json:"subagent,omitempty"` // empty for the main transcript, run/id for a workflow
}

// MergeCopy retains the largest observation of each counter of the same request. A fork or a checkpoint
// can contain only a prefix of a streamed reply. The first source keeps credit for the request.
func (r *SessionUsageRow) MergeCopy(other SessionUsageRow) {
	r.Input = max(r.Input, other.Input)
	r.Output = max(r.Output, other.Output)
	r.CacheRead = max(r.CacheRead, other.CacheRead)
	r.CacheWrite = max(r.CacheWrite, other.CacheWrite)
	r.CacheWrite1h = max(r.CacheWrite1h, other.CacheWrite1h)
	r.Fast = r.Fast || other.Fast
	if r.Model == "" {
		r.Model = other.Model
	}
}
