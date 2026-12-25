package orcart

import (
	"context"
	"errors"
	"time"
)

// CapActivityMarks identifies hosts with conversation read marks and bounded setRead.
const CapActivityMarks = "agent-activity.marks.v1"

// ActivityMarks follows the owner's pane marks independently of worktree.ps. An activity cleared
// from the list is not evidence that the user saw its result. Only the bridge's poller owns this cache.
type ActivityMarks struct {
	epoch        string
	revision     int64
	read, unread map[string]int64
	through      map[string]int64 // how far each pane was ever read: a reminder takes its read mark away, not the reading
}

// Refresh reads one snapshot or delta for all panes. Keep the last good marks through a failed poll:
// they can only acknowledge the same or an earlier turn of the same pane.
func (m *ActivityMarks) Refresh(ctx context.Context, c *Client) error {
	params := map[string]any{}
	if m.epoch != "" {
		params["epoch"], params["sinceRevision"] = m.epoch, m.revision
	}
	var r struct {
		Epoch     string `json:"epoch"`
		Revision  int64  `json:"revision"`
		Reset     bool   `json:"reset"`
		Unchanged bool   `json:"unchanged"`
		Marks     *struct {
			Read   map[string]*int64 `json:"acknowledgedAgentsByPaneKey"`
			Unread map[string]*int64 `json:"manuallyUnreadTurnsByPaneKey"`
		} `json:"marks"`
	}
	if err := c.Call(ctx, time.Second, "agentActivity.marks", params, &r); err != nil {
		return err
	}
	if r.Unchanged && r.Epoch == m.epoch && r.Revision == m.revision {
		return nil
	}
	if r.Epoch == "" || r.Marks == nil || !r.Reset && (r.Epoch != m.epoch || r.Revision < m.revision) {
		return errors.New("invalid agent activity snapshot")
	}
	if r.Reset {
		m.read, m.unread = make(map[string]int64), make(map[string]int64)
	}
	applyMarks(m.read, r.Marks.Read)
	applyMarks(m.unread, r.Marks.Unread)
	if m.through == nil {
		m.through = make(map[string]int64)
	}
	for key, stamp := range r.Marks.Read {
		if stamp != nil {
			m.through[key] = max(m.through[key], *stamp)
		}
	}
	m.epoch, m.revision = r.Epoch, r.Revision
	return nil
}

func applyMarks(dst map[string]int64, delta map[string]*int64) {
	for key, stamp := range delta {
		if stamp == nil {
			delete(dst, key)
		} else {
			dst[key] = *stamp
		}
	}
}

// Read and MarkedUnread compare with the start of the current state, as Orca does.
// updatedAt can move when a chat title changes without a new reply.
func (m *ActivityMarks) Read(row AgentRow) bool {
	return row.StateStartedAt > 0 && m.read[row.PaneKey] >= row.StateStartedAt
}

// ReadThrough is how far the user ever read the row's pane in Orca, as far as this cache has seen: an earlier result
// stays read when the next turn is not, or when the user asks to be reminded of one. Zero when they have not.
func (m *ActivityMarks) ReadThrough(row AgentRow) time.Time {
	if at := m.through[row.PaneKey]; at > 0 {
		return time.UnixMilli(at).UTC()
	}
	return time.Time{}
}

func (m *ActivityMarks) MarkedUnread(row AgentRow) bool {
	return row.StateStartedAt > 0 && !m.Read(row) && m.unread[row.PaneKey] == row.StateStartedAt
}

// MarkActivityRead marks one result up to its own completion, even if the next turn has already arrived.
func (c *Client) MarkActivityRead(ctx context.Context, paneKey string, through int64) error {
	if paneKey == "" || through <= 0 {
		return errors.New("missing completed agent turn")
	}
	var reply struct {
		Applied bool `json:"applied"`
	}
	if err := c.Call(ctx, CallTimeout, "agentActivity.setRead", map[string]any{
		"paneKeys": []string{paneKey}, "read": true, "upToTimestamp": through,
	}, &reply); err != nil {
		return err
	}
	if !reply.Applied {
		return errors.New("agent read mark was not applied")
	}
	return nil
}
