package orcart

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// A chat's queue (#41192): a message sent while the chat's agent works waits in Orca, which starts the waiting ones in
// order, one turn each. The newest history page lists them (Client.Head), and each can be taken out, moved, or sent
// ahead of the running turn's end. Nothing on the local socket says that a queue changed. Checked on Orca 1.4.277 to
// 1.4.322 (docs/integrations/orca.md "Structured sessions").

// The capabilities (Status.Capabilities) of a chat's queue: a host without one has no such methods.
const (
	// CapChatQueue: a waiting message can be taken out (DropQueued) and sent now (SendQueued).
	CapChatQueue = "agent-session.queued-messages.v2"
	// CapChatQueueOrder: and moved (MoveQueued).
	CapChatQueueOrder = "agent-session.queued-message-reorder.v1"
)

// What Options.Steering says a chat does with a message sent for its running turn: its agent takes the message into the
// turn, or cannot, and Orca holds the message until the turn ends.
const (
	SteerInject = "inject"
	SteerQueue  = "queue"
)

// queuePage is what a history page says of the chat's queue, read as the journal's rows are: a field of another shape than
// the one known here (a newer Orca's) counts as empty, and never costs the chat its head.
type queuePage struct {
	QueuedMessages json.RawMessage `json:"queuedMessages"`
	Submissions    json.RawMessage `json:"submissions"`
	LatestTurn     json.RawMessage `json:"latestTurn"`
}

func readLoosely(raw json.RawMessage, v any) {
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, v) // goes on after a value of another shape
	}
}

// waiting are the messages people typed that wait, in the order Orca sends them.
func (p queuePage) waiting() []JournalItem {
	var cards []struct {
		MessageID string `json:"messageId"`
		// Unattended: no person typed it here (another agent's mail, a scheduled run). The body's origin says so too, for a
		// message Orca wrote for a person (a bot's first one, a card's answer).
		Unattended bool        `json:"unattended"`
		Body       JournalBody `json:"body"`
	}
	readLoosely(p.QueuedMessages, &cards)
	var out []JournalItem
	for _, m := range cards {
		if m.MessageID != "" && !m.Unattended && m.Body.Origin == "" {
			out = append(out, JournalItem{ItemID: m.MessageID, Body: m.Body})
		}
	}
	return out
}

// taken are the messages on their way to the agent, which has not answered to them yet, by the id they waited under (one
// that never waited, by its own). Orca's journal has them already. True: the agent's own record cannot, because Orca still
// holds the message (the turn ends first, or the agent starts) or gave it to the turn that runs, which reads it when it
// gets there. False: the agent starts a turn with it. held are those of them Orca still holds.
func (p queuePage) taken() (taken, held map[string]bool) {
	var submissions []sentMessage
	var latest struct {
		Turn struct {
			State     string  `json:"state"`
			StartedAt float64 `json:"startedAt"`
		} `json:"turn"`
	}
	readLoosely(p.Submissions, &submissions)
	readLoosely(p.LatestTurn, &latest)
	taken, held = map[string]bool{}, map[string]bool{}
	for _, s := range submissions {
		if s.DispatchState != "pending" {
			continue
		}
		id := cmp.Or(s.QueuedMessageID, s.ClientMessageID)
		joins := latest.Turn.State == "running" && latest.Turn.StartedAt < s.SubmittedAt
		if taken[id] = s.held() || joins; s.held() {
			held[id] = true
		}
	}
	return taken, held
}

// SendChat is agentSession.send: text and images (files on this machine) as the user's next message. While a turn runs it
// waits in the chat's queue, or, with steer, goes into that turn when the agent can take it there (SteerInject). queued:
// Orca put it in the queue, where w.OperationID names it. Orca answers once it took the message, before the agent does; a
// message sent again answers what became of it, an error when the agent may never have got it (stopped while it started).
func (c *Client) SendChat(ctx context.Context, w Write, text string, images []string, steer bool) (queued bool, err error) {
	var blocks []any
	if t := strings.TrimRight(text, " \t\r\n"); t != "" {
		blocks = append(blocks, map[string]any{"type": "text", "text": t})
	}
	for _, p := range images {
		blocks = append(blocks, map[string]any{"type": "image-ref", "path": p})
	}
	if len(blocks) == 0 {
		return false, fmt.Errorf("orca agentSession.send: nothing to send")
	}
	fields := map[string]any{"body": map[string]any{"kind": "message", "role": "user", "blocks": blocks}}
	if !steer {
		fields["delivery"] = "queue-if-active"
	}
	var sent struct {
		Queued *struct {
			State string `json:"state"`
		} `json:"queued"`
		Submission struct {
			DispatchState string `json:"dispatchState"`
			Reason        string `json:"reason"`
		} `json:"submission"`
	}
	if err = c.mutate(ctx, "agentSession.send", "agentSession.send", w, fields, &sent); err != nil {
		return false, err
	}
	switch sent.Submission.DispatchState {
	case "unknown":
		return false, &Error{Method: "agentSession.send", Code: "agent_session_operation_unknown", Message: sent.Submission.Reason}
	case "rejected":
		return false, &Error{Method: "agentSession.send", Code: "agent_session_refused", Message: sent.Submission.Reason}
	}
	// A message sent again after it was taken out of the queue answers as withdrawn: it waits no more.
	return sent.Queued != nil && sent.Queued.State != "withdrawn", nil
}

// SendSession is SendChat behind the running turn, for a caller that does not ask whether the message waits.
func (c *Client) SendSession(ctx context.Context, w Write, text string, images []string) error {
	_, err := c.SendChat(ctx, w, text, images, false)
	return err
}

// DropQueued is agentSession.queuedMessageDelete: the waiting message id leaves the queue. false: Orca took it out for
// the agent already, and it stays where it went. One nobody finds there any more has left.
func (c *Client) DropQueued(ctx context.Context, w Write, id string) (bool, error) {
	var res struct {
		Disposition string `json:"disposition"`
	}
	err := c.mutate(ctx, "agentSession.queuedMessageDelete", "agentSession.queuedMessageDelete", w, map[string]any{"messageId": id}, &res)
	return err == nil && res.Disposition != "dispatched", err
}

// MoveQueued is agentSession.queuedMessageMove: the waiting message id goes right before the message before, or to the
// queue's end (""). false: one of the two does not wait any more, and nothing moved.
func (c *Client) MoveQueued(ctx context.Context, w Write, id, before string) (bool, error) {
	fields := map[string]any{"messageId": id, "beforeMessageId": nil}
	if before != "" {
		fields["beforeMessageId"] = before
	}
	var res struct {
		Status string `json:"status"`
	}
	err := c.mutate(ctx, "agentSession.queuedMessageMove", "agentSession.queuedMessageMove", w, fields, &res)
	return err == nil && res.Status == "moved", err
}

// SendQueued is agentSession.queuedMessageSend: the waiting message id goes to the agent now, into the running turn where
// the agent takes one there; a chat whose agent does not (SteerQueue) has it as soon as the turn ends. The rest of the
// queue follows in order, also one Orca had paused (after a stop, or while the chat was closed).
func (c *Client) SendQueued(ctx context.Context, w Write, id string) error {
	return c.mutate(ctx, "agentSession.queuedMessageSend", "agentSession.queuedMessageSend", w, map[string]any{"messageId": id}, nil)
}
