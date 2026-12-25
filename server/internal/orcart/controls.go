package orcart

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
)

// A chat's controls beyond sending (#17046): its name (agentSession.rename), going back to before one of the user's
// messages (agentSession.rewind), and its notifications (agentSession.acknowledgeAttention). Each is a capability of
// status.get that an older Orca does not have. Checked on Orca 1.4.277 (docs/integrations/orca.md "Structured
// sessions").

// The capabilities (Status.Capabilities) of a chat's controls: a host without one has no such method.
const (
	CapChatRename   = "agent-session.structured.rename.v1"
	CapChatRewind   = "agent-session.rewind.v1"
	CapAttentionAck = "agent-session.attention-ack.v1"
	// CapChatRewindFiles: a rewind can put the files back too (RewindCheckpoint, Rewind with files), since Orca 1.4.292.
	CapChatRewindFiles = "agent-session.rewind-files.v1"
)

// Orca looks for a checkpoint for up to 15 seconds, and gives each Git step of putting the files back 30.
const (
	rewindCheckpointTimeout = 20 * time.Second
	rewindFilesTimeout      = time.Minute
)

// Has: the runtime's status says it has capability c.
func (s *Status) Has(c string) bool { return s != nil && slices.Contains(s.Capabilities, c) }

// Rename is agentSession.rename: the chat's name, as the user gave it.
func (c *Client) Rename(ctx context.Context, sessionID, name string) error {
	return c.Call(ctx, WriteTimeout, "agentSession.rename", map[string]any{"sessionId": sessionID, "name": name}, nil)
}

// RewindCheckpoint is agentSession.rewindCheckpoint: whether Orca can put the files of the chat's folder back to where
// they were before the user's message itemID. "" when it can, else why not in Orca's word: "no-checkpoint",
// "capture-failed" and "checkpoint-unavailable" (it has none of that moment), "non-git" (the folder is in no Git
// repository), "workspace-busy" (another chat works there). It changes nothing.
func (c *Client) RewindCheckpoint(ctx context.Context, sessionID, itemID string) (string, error) {
	var res struct {
		CanRestoreFiles bool   `json:"canRestoreFiles"`
		Reason          string `json:"reason"`
	}
	params := map[string]any{"sessionId": sessionID, "itemId": itemID}
	if err := c.Call(ctx, rewindCheckpointTimeout, "agentSession.rewindCheckpoint", params, &res); err != nil || res.CanRestoreFiles {
		return "", err
	}
	return cmp.Or(res.Reason, "checkpoint-unavailable"), nil
}

// Rewind is agentSession.rewind: the chat goes back to before the user's message itemID, in the journal epoch the
// caller read it in, and with files the files of its folder too. Orca refuses one whose epoch moved on (RewindRefusal
// "stale-epoch"), one it cannot do now ("busy") and files it has no checkpoint of (RewindCheckpoint's words), and
// nothing changed then. It puts the chat back first and the files after it, so those can fail alone. restored: the files
// are as they were before the message. partly: some are, and Orca could not undo that. Neither: they were left as they are.
func (c *Client) Rewind(ctx context.Context, w Write, itemID, epoch string, files bool) (restored, partly bool, err error) {
	fields := map[string]any{"itemId": itemID, "expectedEpoch": epoch}
	if files {
		fields["restoreFiles"] = true
		w.timeout = rewindFilesTimeout
	}
	var done struct {
		Restored bool `json:"filesRestored"`
		Partly   bool `json:"filesRollbackIncomplete"`
	}
	if err := c.mutate(ctx, "agentSession.rewind", "agentSession.rewind", w, fields, &done); err != nil {
		return false, false, err
	}
	return files && done.Restored, files && !done.Restored && done.Partly, nil
}

// RewindRefusal is why Orca refused a rewind ("stale-epoch", "busy"…, from its refusal message
// "agent_session_rewind:<reason>"); "" for any other error.
func RewindRefusal(err error) string {
	var e *Error
	if !errors.As(err, &e) {
		return ""
	}
	reason, _ := strings.CutPrefix(e.Message, "agent_session_rewind:")
	if reason == e.Message {
		return ""
	}
	return reason
}

// Seen acknowledges notifications through a journal cursor. Conversation read marks use agentActivity.setRead.
func (c *Client) Seen(ctx context.Context, sessionID, epoch string, seq int64) error {
	return c.Call(ctx, CallTimeout, "agentSession.acknowledgeAttention", map[string]any{"sessionId": sessionID,
		"observedCursor": HistoryCursor{Epoch: epoch, Sequence: seq}}, nil)
}

// effortsOf reads a model's efforts, which Orca lists as strings or as {value, label}.
func effortsOf(raw []json.RawMessage) []string {
	var out []string
	for _, r := range raw {
		var s string
		if json.Unmarshal(r, &s) == nil && s != "" {
			out = append(out, s)
			continue
		}
		var o struct {
			Value string `json:"value"`
		}
		if json.Unmarshal(r, &o) == nil && o.Value != "" {
			out = append(out, o.Value)
		}
	}
	return out
}
