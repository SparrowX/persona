package turnresume

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func refusedSend(code, data string) error {
	return &rpc.Error{Code: code, Message: "refused", Data: json.RawMessage(data)}
}

// launcherPending is the node's answer while the manager has not sent it the launcher list.
var launcherPending = refusedSend("", `{"delivered":"none","retryable":true}`)

// refusedOnce is an interrupted turn whose first continuation the node refused with err.
func refusedOnce(t *testing.T, started time.Time, err error) *resumeHarness {
	t.Helper()
	h := longTurn(started, 10*time.Minute, time.Minute)
	h.fh.sendErr = err
	h.sweep(t, started)
	return h
}

// sweep runs one scan of a new manager, after the pause between two scans.
func (h *resumeHarness) sweep(t *testing.T, started time.Time) {
	t.Helper()
	h.pass(turnResumeScanEvery)
	New(h.host).Sweep(t.Context(), started)
}

func TestRefusedContinuationIsSentOnceMore(t *testing.T) {
	for name, err := range map[string]error{
		"launchers pending":   launcherPending,
		"preparation timeout": refusedSend(devicewire.CodeDeadline, `{"delivered":"none","retryable":true,"stage":"preparation_timeout"}`),
		"conversation busy":   refusedSend(assistantwire.CodeConversationBusy, `{"delivered":"none","reason":"turn"}`),
	} {
		t.Run(name, func(t *testing.T) {
			started := time.Now()
			h := refusedOnce(t, started, err)
			h.expect(t, db.TurnRecoverable, 1, 0)
			h.fh.sendErr = nil
			h.sweep(t, started)
			h.sweep(t, started)
			h.expect(t, db.TurnResuming, 2, 0)
			if h.fh.sentParams[0]["client_msg_id"] == h.fh.sentParams[1]["client_msg_id"] {
				t.Fatal("the second attempt reused the settled delivery id")
			}
		})
	}
}

// Every sweep is a new manager here, so the count that stops a third attempt is the ledger's.
func TestContinuationRefusedTwiceLeavesOneNotice(t *testing.T) {
	started := time.Now()
	h := refusedOnce(t, started, launcherPending)
	h.sweep(t, started)
	h.expect(t, db.TurnNeedsManual, 2, 1)
	h.sweep(t, started)
	h.expect(t, db.TurnNeedsManual, 2, 1)
}

// A manager that dies after the refusal, before recording it, leaves the claim behind.
func TestRefusalLostInARestartLeavesTheNotice(t *testing.T) {
	started := time.Now()
	h := refusedOnce(t, started, context.Canceled)
	expired := time.Now().Add(-time.Second)
	h.fs.rows[rapidOwnerID].ClaimExpiresAt = &expired
	h.pass(turnResumeStallAfterGone)
	h.sweep(t, started)
	h.expect(t, db.TurnNeedsManual, 1, 1)
}

func TestUncertainContinuationIsNeverResent(t *testing.T) {
	for name, err := range map[string]error{
		"timeout":          context.DeadlineExceeded,
		"connection lost":  rpc.ErrClosed,
		"receipt unknown":  refusedSend(assistantwire.CodeChannelSendInDoubt, `{"delivered":"unknown","retryable":true}`),
		"no delivery word": errors.New("refused"),
		"held by the hub":  refusedSend(assistantwire.CodeConversationBusy, `{"delivered":"none","reason":"background_tasks"}`),
	} {
		t.Run(name, func(t *testing.T) {
			started := time.Now()
			h := refusedOnce(t, started, err)
			h.sweep(t, started)
			h.expect(t, db.TurnResuming, 1, 0)
		})
	}
}

func TestLastingRefusalLeavesTheNoticeAtOnce(t *testing.T) {
	for _, code := range []string{proto.CodeClaudeMissing, proto.CodeLauncherMissing, assistantwire.CodeAssistantStartFailed} {
		h := refusedOnce(t, time.Now(), refusedSend(code, `{"delivered":"none"}`))
		h.expect(t, db.TurnNeedsManual, 1, 1)
	}
}

// What happened between the two attempts decides whether the second is made.
func TestRefusedContinuationYieldsToWhatHappenedSince(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*resumeHarness)
		state  string
	}{
		"owner wrote again":   {func(h *resumeHarness) { h.fs.ownerGen++; h.fs.latest = "owner-2" }, db.TurnCancelled},
		"owner stopped":       {func(h *resumeHarness) { h.fs.stopGen++ }, db.TurnCancelled},
		"conversation moved":  {func(h *resumeHarness) { h.conv.Epoch++ }, db.TurnCancelled},
		"answered":            {func(h *resumeHarness) { h.answer() }, db.TurnDone},
		"runtime still works": {func(h *resumeHarness) { h.fh.execution.State = proto.ExecutionRunning }, db.TurnRecoverable},
	} {
		t.Run(name, func(t *testing.T) {
			started := time.Now()
			h := refusedOnce(t, started, launcherPending)
			tc.change(h)
			h.sweep(t, started)
			h.expect(t, tc.state, 1, 0)
		})
	}
}

func (h *resumeHarness) answer() {
	last := h.fh.items[len(h.fh.items)-1]
	h.fh.items = append(h.fh.items, proto.Item{ID: "answer", Seq: last.Seq + 1, Role: "assistant", Kind: proto.KindText, Text: "Done.", TS: time.Now()})
}
