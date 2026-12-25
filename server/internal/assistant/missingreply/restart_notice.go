package missingreply

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// SettledSession resolves an end event and classifies its failure without
// logging words from the runtime, which may include a credential.
func (c *Component) SettledSession(ctx context.Context, machine, sid string) (sess proto.Session, failed, ok bool) {
	sess, ok = c.host.DecoratedSession(machine, sid)
	if !ok {
		sess, ok = c.host.Session(ctx, machine, sid)
	}
	if !ok || !sess.Assistant || sess.Status == proto.StatusWorking || sess.Starting || sess.IsDeleted() {
		return sess, false, false
	}
	sess.TurnError, sess.TurnErrorKind = models.LatestTurnError(sess)
	failed = strings.TrimSpace(sess.TurnError) != ""
	if failed {
		c.host.Logf("assistant %s: turn failed (launcher %s, kind %s, code %s)", sid, cmp.Or(sess.Launcher, "claude"),
			cmp.Or(sess.TurnErrorKind, "-"), cmp.Or(sess.TurnErrorCode, models.TurnErrorCode(sess.TurnError), "-"))
	}
	return sess, failed, true
}

type turnReplyNoticeStore interface {
	TurnExecutionForReply(context.Context, string, string, string) (*db.TurnExecution, error)
	FinishTurnWithNotice(context.Context, db.TurnExecution, string, db.FeedRow) (settled, inserted bool, err error)
}

// RecoverSettled runs the ordinary missing-reply recovery for a settled turn. One from before
// this manager's start belongs to the restart scan, unless its process outlived the restart:
// the scan never touches a live process, so nobody else would ask for the reply.
func (c *Component) RecoverSettled(ctx context.Context, machine string, sess proto.Session) {
	if ctx.Err() != nil || sess.IsDeleted() ||
		sess.Capabilities != nil && sess.Capabilities.StopCause == proto.StopRestart {
		return
	}
	h, wired := c.host.(funcHost)
	if !wired {
		c.Recover(ctx, machine, sess)
		return
	}
	live := h.e.processLive != nil && h.e.processLive(ctx, machine, sess.SessionID)
	New(&turnReplyHost{Host: h, machine: machine, started: h.e.started, live: live, publish: h.e.publishNotice}).Recover(ctx, machine, sess)
}

var errRestartOwnsReply = errors.New("the restart recovery owns this turn")

// turnReplyHost ties one Recover call to the turn ledger. It learns the owner input from the
// page Recover reads, and settles that turn in the transaction that writes its notice.
type turnReplyHost struct {
	Host
	machine string
	started time.Time
	live    bool // the conversation's process is running
	publish func(context.Context, string, assistantwire.FeedItem)
	input   string // the owner input's client_msg_id
}

// HistorySource withholds the page of a turn the restart scan owns, so only one of the two
// recoveries can act on it.
func (h *turnReplyHost) HistorySource(ctx context.Context, machine, method string, params, out any) error {
	if err := h.Host.HistorySource(ctx, machine, method, params, out); err != nil || method != assistantwire.DeviceSessionItems {
		return err
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return err
	}
	var page struct {
		Items []struct {
			ClientMsgID string `json:"client_msg_id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &page); err != nil || len(page.Items) == 0 {
		return err
	}
	h.input = page.Items[0].ClientMsgID
	store, ok := h.Store().(turnReplyNoticeStore)
	if !ok || h.input == "" {
		return nil
	}
	p, _ := params.(map[string]any)
	sid, _ := p["session_id"].(string)
	turn, err := store.TurnExecutionForReply(ctx, machine, sid, h.input)
	if err == nil && turn != nil && h.scanOwns(turn) {
		err = errRestartOwnsReply
	}
	return err
}

// scanOwns reports whether the restart recovery decides turn. It keeps a turn it already
// continued or settled, whatever the process does now.
func (h *turnReplyHost) scanOwns(turn *db.TurnExecution) bool {
	if turn.State == db.TurnResuming || turn.AutoResumeCount > 0 {
		return true
	}
	if h.started.IsZero() || !turn.CreatedAt.Before(h.started) {
		return false
	}
	return !h.live || turn.FinishedAt != nil
}

// AppendFeedOnce commits the notice, with the ref and body it was given, together with the
// ledger row of its turn. A turn the ledger never recorded keeps the plain feed write.
func (h *turnReplyHost) AppendFeedOnce(ctx context.Context, id, conversation, kind, ref string, body any) (bool, error) {
	// The caller's context outlives its own deadline on purpose, but not this manager.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(h.RunCtx(), cancel)()
	if store, ok := h.Store().(turnReplyNoticeStore); ok && kind == assistantwire.FeedNotice && h.input != "" {
		turn, err := store.TurnExecutionForReply(ctx, h.machine, conversation, h.input)
		if err != nil {
			return false, err
		}
		if turn != nil {
			if h.scanOwns(turn) {
				return false, nil // the ordinary retry does not own this turn
			}
			_, inserted, err := finishTurnNotice(ctx, store, h.publish, *turn, "missing reply retry exhausted", id, ref, body)
			return inserted, err
		}
	}
	return h.Host.AppendFeedOnce(ctx, id, conversation, kind, ref, body)
}

// replyNoticeID names the one notice of an owner input. The ordinary recovery uses the same
// id, so the feed keeps a single notice whichever of the two writes it.
func replyNoticeID(machine, sid, input string) string {
	return fmt.Sprintf("assistant-reply-%x", sha256.Sum256([]byte(machine+"\x00"+sid+"\x00"+input)))
}

// RestartNotice binds the existing conversation notice to the transaction
// that moves a recoverable owner input to manual recovery.
func RestartNotice(h platform.Base, publish func(context.Context, string, assistantwire.FeedItem)) func(context.Context, db.TurnExecution, string, string) (bool, error) {
	return func(ctx context.Context, turn db.TurnExecution, reason, itemID string) (bool, error) {
		store, ok := h.Store().(turnReplyNoticeStore)
		if !ok {
			return false, nil
		}
		id := replyNoticeID(turn.SegmentMachine, turn.SegmentSession, itemID)
		if itemID == "" {
			id = replyNoticeID(turn.Machine, turn.Session, "restart:"+turn.ClientMsgID)
		}
		settled, _, err := finishTurnNotice(ctx, store, publish, turn, reason, id, itemID,
			assistantwire.FeedNoticeBody{Text: i18n.T(h.Lang(ctx), "injected.restart_interrupted"), Cause: assistantwire.NoticeCauseRestart})
		return settled, err
	}
}

func finishTurnNotice(ctx context.Context, store turnReplyNoticeStore, publish func(context.Context, string, assistantwire.FeedItem), turn db.TurnExecution, reason, id, ref string, content any) (settled, inserted bool, err error) {
	body, err := json.Marshal(content)
	if err != nil {
		return false, false, err
	}
	at := time.Now().UTC()
	settled, inserted, err = store.FinishTurnWithNotice(ctx, turn, reason, db.FeedRow{
		ID: id, Conversation: turn.Session, At: at, Kind: assistantwire.FeedNotice, Ref: ref, Body: body,
	})
	if inserted && publish != nil {
		publish(ctx, turn.Session, assistantwire.FeedItem{
			ID: id, Conversation: turn.Session, At: at, Kind: assistantwire.FeedNotice, Ref: ref, Body: body,
		})
	}
	return settled, inserted, err
}

// ReplyAttempted reads the ordinary missing-reply claim before restart recovery
// spends its budget. The claim can have committed before its send was recorded.
func ReplyAttempted(h platform.Base) func(context.Context, db.TurnExecution) (bool, error) {
	return func(ctx context.Context, turn db.TurnExecution) (bool, error) {
		store, ok := h.Store().(replyInputStore)
		if !ok {
			return false, nil
		}
		var input replyInput
		_, err := store.Setting(ctx, replyInputPrefix+turn.Machine+"/"+turn.Session, &input)
		return input.ID == turn.ClientMsgID && input.Attempted, err
	}
}
