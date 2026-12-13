package sharedresources

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type laneNotice struct {
	Seq                                      int64
	Lane, ID, Kind, Reason, Machine, Session string
	Until, ClaimedUntil                      time.Time
	Retry                                    bool
}

// Claim after commit, with a short retry lease. Concurrent managers cannot both
// dequeue the same notice. A restart reuses the same client message id.
func (c *Component) deliverLaneNotices(ctx context.Context) error {
	var notices []laneNotice
	now := c.now().UTC()
	err := c.laneTransaction(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE resource_lane_events SET notify_after=NULL
   WHERE notify_after IS NOT NULL AND notify_until<=$1`, now); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `WITH due AS (
    SELECT seq FROM resource_lane_events
    WHERE notify_after<=$1 AND notify_until>$1 ORDER BY notify_after,seq LIMIT 16 FOR UPDATE SKIP LOCKED
   ) UPDATE resource_lane_events e SET notify_after=$2 FROM due WHERE e.seq=due.seq
   RETURNING e.seq,e.lane,e.lease_id,e.kind,e.reason,e.machine,e.session,e.notify_until,e.notify_after,e.attempted_at IS NOT NULL`, now, now.Add(15*time.Second))
		if err != nil {
			return err
		}
		notices, err = pgx.CollectRows(rows, pgx.RowToStructByPos[laneNotice])
		return err
	})
	if err != nil {
		return err
	}
	var sends errgroup.Group
	sends.SetLimit(8)
	for _, n := range notices {
		sends.Go(func() error {
			check, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			sent, err := c.sendLaneNotice(check, n)
			if !sent || err != nil {
				return err
			}
			return c.laneTransaction(ctx, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `UPDATE resource_lane_events SET notify_after=NULL,notified_at=$2 WHERE seq=$1`, n.Seq, c.now().UTC())
				return err
			})
		})
	}
	return sends.Wait()
}

// Mark an attempt only after the recipient is ready. The conditional write
// also drops invitations already cancelled, claimed or taken by another sweep.
func (c *Component) markLaneAttempt(ctx context.Context, n laneNotice, attempted bool) (bool, error) {
	var current bool
	err := c.laneTransaction(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE resource_lane_events SET attempted_at=CASE WHEN $1 THEN $2::timestamptz ELSE NULL END
    WHERE seq=$3 AND notify_after=$4 AND notify_after>$2 AND notify_until>$2`, attempted, c.now().UTC(), n.Seq, n.ClaimedUntil)
		current = tag.RowsAffected() == 1
		return err
	})
	return current, err
}

func (c *Component) sendLaneNotice(ctx context.Context, n laneNotice) (bool, error) {
	row, gone := c.host.LaneSession(ctx, n.Machine, n.Session)
	if gone || row.SessionID != n.Session || row.Assistant || !c.now().Before(n.Until) {
		return false, nil
	}
	// A lease has at most one notice of each kind. Its random id also
	// prevents an old echo matching a new manager's sequence after restore.
	id := "lane-" + n.ID + "-" + n.Kind
	if n.Retry {
		var echo proto.SessionEchoStatus
		if err := c.host.Call(ctx, n.Machine, proto.MethodSessionEchoStatus, map[string]string{"session_id": n.Session, "client_msg_id": id}, &echo); err != nil || echo.State != proto.EchoKnownUnseen {
			return err == nil && echo.State == proto.EchoSeen, nil
		}
	}
	resume := relaypriority.A2AResumeAllowed(row, true)
	if !resume && (!relaypriority.A2AEndpointSendable(row) || !relaypriority.A2AIdle(row)) {
		return false, nil
	}
	if current, err := c.markLaneAttempt(ctx, n, true); !current || err != nil {
		return false, err
	}
	text := prompts.RenderResourceLaneNotice(n.Kind, n.Lane, n.ID, n.Reason, n.Until.UTC().Format(time.RFC3339))
	params := map[string]any{"session_id": n.Session, "text": text, "client_msg_id": id,
		"message_source": &proto.MessageSource{Kind: proto.SourceNotice, Title: "Persona"}}
	method := "session.a2a.send"
	if resume {
		if row.Capabilities.A2AWakeOnSend {
			params["a2a_wake_on_send"] = true
		} else {
			method = "session.a2a.wake"
		}
	}
	var reply struct {
		Queued  bool
		Session proto.Session
	}
	// The node enforces idle-only delivery again. No sender session, task, or
	// reply queue is created. An old message cannot grant a slot without claim.
	if err := c.host.Call(ctx, n.Machine, method, params, &reply); err != nil {
		if callerror.A2ANoDelivery(err) {
			_, err = c.markLaneAttempt(ctx, n, false)
			return false, err
		}
		return false, nil
	}
	return !reply.Queued && (method == "session.a2a.send" || reply.Session.SessionID == n.Session && reply.Session.StartError == ""), nil
}
