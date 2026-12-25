// Wave 12-3b Codex Send-now state machine: deliver the first/unique queued
// message immediately, steering the running turn or starting the stored
// submission on a paused/idle thread. The codexConn/proc mutexes and the node
// queue cache stay in the root; this package drives the narrow CodexSendNowDeps
// port and the raw-JSON call seam.
package assistant

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/node/codexqueue"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/rpc"
)

// CodexSendNowDeps is the locked node state Send-now reads and mutates. Each
// accessor copies under the same lock the original code held.
type CodexSendNowDeps interface {
	ThreadSnapshot() (thread, turnID, endedTurn string)
	SetTurn(id string)
	SetProcBusy()
	CachedWant(thread string) ([]string, bool)
	RememberTexts(thread string, texts []string)
	RememberQueue(ctx context.Context, thread string)
	NotifySessions()
}

// CodexSendNow runs the Send-now flow for one assistant conversation.
func CodexSendNow(ctx context.Context, call CodexQueueCallFunc, d CodexSendNowDeps) error {
	thread, turnID, endedTurn := d.ThreadSnapshot()
	if thread == "" {
		return queueRefusal("nothing_queued", "nothing is queued for the conversation any more", nil)
	}
	entries, err := ListCodexQueue(ctx, call, thread)
	if err != nil {
		return queueRefusal("codex_read_only", "Persona could not read Codex's queue: "+err.Error(), nil)
	}
	if len(entries) == 0 {
		return queueRefusal("nothing_queued", "nothing is queued for the conversation any more", nil)
	}
	want := ""
	if cached, fresh := d.CachedWant(thread); fresh && len(cached) > 0 {
		want = cached[0]
	}
	activeTurn := turnID != "" && turnID != endedTurn
	interrupted := false
	if !activeTurn {
		if id, paused, ok := CodexTurnState(ctx, call, thread); ok {
			interrupted = paused
			if id != "" {
				activeTurn, turnID = true, id
			}
		}
	}
	if want == "" && len(entries) > 0 {
		want = entries[0].Text()
	}
	if activeTurn {
		entry, perr := codexqueue.PlanCodexQueuedNow(want, entries)
		if perr != nil {
			return perr
		}
		steerParams, _ := json.Marshal(map[string]any{
			"threadId":       thread,
			"expectedTurnId": turnID,
			"input": []map[string]any{{
				"type": "text", "text": entry.Text(), "text_elements": []any{},
			}},
		})
		if err := call(ctx, "turn/steer", steerParams, nil); err != nil {
			return err
		}
		deleteParams, _ := json.Marshal(map[string]any{
			"threadId":           thread,
			"queuedSubmissionId": entry.ID(),
		})
		if err := call(ctx, "thread/queue/delete", deleteParams, nil); err != nil {
			return queueRefusal("send_now_in_doubt",
				"the Codex message was sent into the running turn but could not be removed from its queue: "+err.Error(),
				map[string]any{"delivered": "unknown"})
		}
		// The delete receipt alone is not enough: verify the submission is actually gone, as the
		// shared driver does, so a stale entry cannot be delivered again at turn end.
		after, lerr := ListCodexQueue(ctx, call, thread)
		if lerr != nil {
			return queueRefusal("send_now_in_doubt",
				"the Codex message was steered in but Persona could not verify its queue removal: "+lerr.Error(),
				map[string]any{"delivered": "unknown"})
		}
		for _, e := range after {
			if e.ID() == entry.ID() {
				return queueRefusal("send_now_in_doubt",
					"the Codex message was steered in but the queue still lists it",
					map[string]any{"delivered": "unknown"})
			}
		}
		texts := make([]string, 0, len(after))
		for _, e := range after {
			if tx := e.Text(); tx != "" {
				texts = append(texts, tx)
			}
		}
		d.RememberTexts(thread, texts)
		d.NotifySessions()
		return nil
	}

	// No running turn. Codex pauses auto-drain only after an interrupted turn; a normally
	// completed turn already drained its queue, so there is nothing safe to start here.
	if !interrupted {
		return queueRefusal("send_now_unsupported",
			"the Codex turn just ended, so Send now cannot steer into it without starting a new turn", nil)
	}
	entry, perr := codexqueue.PlanCodexQueuedStart(want, entries)
	if perr != nil {
		return perr
	}
	var started struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	startParams, _ := json.Marshal(map[string]any{
		"threadId":           thread,
		"queuedSubmissionId": entry.ID(),
	})
	if err := call(ctx, "thread/queue/start", startParams, &started); err != nil {
		var rejected *nodekit.CodexError
		if errors.As(err, &rejected) {
			return queueRefusal("send_now_unsupported", rejected.Error(), nil)
		}
		return err
	}
	d.SetTurn(started.Turn.ID)
	d.SetProcBusy()
	d.RememberQueue(ctx, thread)
	d.NotifySessions()
	return nil
}

// queueRefusal matches the node refusal envelope: delivery is never "none"
// because the message was not completed through this path.
func queueRefusal(code, message string, data map[string]any) error {
	if data == nil {
		data = map[string]any{}
	}
	data["delivered"] = "none"
	b, _ := json.Marshal(data)
	return &rpc.Error{Code: code, Message: message, Data: b}
}
