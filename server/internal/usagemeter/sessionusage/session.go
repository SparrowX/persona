package sessionusage

import (
	"context"
	"errors"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Session combines files from a single history. Only the manager knows which histories
// belong to a task and which requests they share.
type Session struct {
	snapshot proto.SessionUsage
	byID     map[string]int
}

// Collect returns one answer per distinct ID. Omit failed reads so the manager keeps
// its last snapshot as stale. A missing or excluded primary yields a definitive miss.
func Collect(ctx context.Context, p proto.SessionUsageParams, visit func(id string, s *Session) error) ([]proto.SessionUsage, error) {
	if len(p.SessionIDs) > proto.SessionUsageLimit {
		return nil, errors.New("too many sessions")
	}
	out := make([]proto.SessionUsage, 0, len(p.SessionIDs))
	seen := make(map[wireids.SessionID]bool)
	for _, id := range p.SessionIDs {
		if seen[id] {
			continue
		}
		seen[id] = true
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		s := Session{snapshot: proto.SessionUsage{SessionID: id}}
		if err := visit(id.String(), &s); err == nil {
			out = append(out, s.snapshot)
		}
	}
	return out, ctx.Err()
}

// Add records an allowed transcript, even if the agent has yet to report usage.
func (s *Session) Add(agent, sub string, rows []proto.SessionUsageRow) {
	s.snapshot.Found, s.snapshot.Agent = true, agent
	for _, r := range rows {
		if r.ID != "" {
			if s.byID == nil {
				s.byID = make(map[string]int)
			}
			if i, ok := s.byID[r.ID]; ok {
				s.snapshot.Rows[i].MergeCopy(r)
				continue
			}
			s.byID[r.ID] = len(s.snapshot.Rows)
		}
		r.Subagent = sub
		s.snapshot.Rows = append(s.snapshot.Rows, r)
	}
}

// AppendAgentUsage appends agent id's own entries, under its id.
func AppendAgentUsage(out []proto.TokenUsage, id string, own []proto.TokenUsage) []proto.TokenUsage {
	for _, u := range own {
		u.ID = "agent:" + id
		out = append(out, u)
	}
	return out
}
