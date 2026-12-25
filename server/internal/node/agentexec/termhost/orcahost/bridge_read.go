package orcahost

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
)

// readTarget is the exact pane and finished turn behind a listed row. The chat id can differ from
// the Persona session id, and the pane key can change when a chat is reopened.
type readTarget struct {
	turn string
	host string
	pane string
	at   int64
}

// projectRead follows the runtime convention: a finished turn seen on the computer is idle. A cleared
// activity, a new tab without a turn and a workspace's unread flag say nothing about a chat's result.
func (b *Bridge) projectRead(chat orcaChat, row *orcawire.SessionRow) (readTarget, bool) {
	a := chat.row
	if row.Status != proto.StatusDone || a == nil || a.State != "done" || a.StateStartedAt <= 0 {
		return readTarget{}, false
	}
	if b.activity.Read(*a) {
		row.Status = proto.StatusIdle
		return readTarget{}, false
	}
	// Never send a local pane key to the manager. A manual reminder also invalidates an earlier receipt.
	row.RuntimeMarkedUnread, row.RuntimeReadAt = b.activity.MarkedUnread(*a), b.activity.ReadThrough(*a)
	id := sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%d\x00%t", b.activityHost, a.PaneKey, a.StateStartedAt, row.RuntimeMarkedUnread))
	row.RuntimeReadTurn = fmt.Sprintf("%x", id[:16])
	return readTarget{turn: row.RuntimeReadTurn, host: b.activityHost, pane: a.PaneKey, at: a.StateStartedAt}, true
}

// seen acknowledges two independent things. A notification cursor never marks the conversation read.
// Only a manager echoing a turn can change the latter. Older pairs keep their notification behavior.
func (b *Bridge) seen(ctx context.Context, orca, turn string) error {
	st := b.status(ctx)
	if turn == "" {
		if !st.Has(orcart.CapAttentionAck) {
			return nil
		}
		page, err := b.c.Journal(ctx, orca, "tail", nil, 1)
		if err != nil {
			return err
		}
		return b.c.Seen(ctx, orca, page.Epoch, page.Live)
	}
	b.mu.Lock()
	target, snapshot := b.readTargets[orca], b.readSnapshot
	b.mu.Unlock()
	if target.turn != turn || !st.Has(orcart.CapActivityMarks) {
		return nil
	}
	var page *orcart.HistoryPage
	var journalErr error
	if st.Has(orcart.CapAttentionAck) {
		page, journalErr = b.c.Journal(ctx, orca, "tail", nil, 1)
	}
	// Capture the cursor before checking the turn again. A later reply cannot be covered by either write.
	trees, _, unchanged, err := b.c.Worktrees(ctx, snapshot)
	if err != nil {
		return err
	}
	if b.c.RuntimeID() != target.host || (!unchanged && !target.current(trees)) || (page != nil && page.Working) {
		return nil
	}
	markErr := b.c.MarkActivityRead(ctx, target.pane, target.at)
	if markErr == nil {
		select {
		case b.readChanged <- struct{}{}:
		default:
		}
	}
	if page != nil {
		journalErr = b.c.Seen(ctx, orca, page.Epoch, page.Live)
	}
	return errors.Join(markErr, journalErr)
}

func (t readTarget) current(trees []orcart.Worktree) bool {
	for _, chat := range orcaOpenChats(trees, nil) {
		a := chat.row
		if a.PaneKey == t.pane {
			return a.State == "done" && a.OwnState() == "done" && a.StateStartedAt == t.at
		}
	}
	return false
}
