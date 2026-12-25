package wa

import (
	"context"
	"time"

	"github.com/nwverse/persona-extensions/extensions/whatsapp/internal/wa/spec"
)

// HubRPCCaller abstracts process-protocol RPC calls to the hub (implemented by *ext.Hub).
type HubRPCCaller interface {
	Call(ctx context.Context, method string, params, result any) error
}

var sentRecordTimeout = 10 * time.Second

type agentSentRecord struct {
	Contribution string         `json:"contribution"`
	Text         string         `json:"text"`
	Target       map[string]any `json:"target"`
	SessionID    string         `json:"session_id,omitempty"`
	MachineID    string         `json:"machine_id,omitempty"`
	MessageRef   string         `json:"message_ref,omitempty"`
	Setting      string         `json:"setting,omitempty"`
	Authored     string         `json:"authored"`
}

func sentRecordOf(run AgentRun, body, messageRef string) agentSentRecord {
	target := map[string]any{
		"chat":     run.ChatJID,
		"reply_to": run.MessageID,
	}
	return agentSentRecord{
		Contribution: spec.ID,
		Text:         body,
		Target:       target,
		SessionID:    run.SessionID,
		MachineID:    run.MachineID,
		MessageRef:   messageRef,
		Setting:      "agent",
		Authored:     "model",
	}
}

// recordSent reports a model-authored /agent reply to the hub's sent-as-user ledger (best effort).
func (a *agentRunner) recordSent(ctx context.Context, run *AgentRun, body, messageRef string) {
	if a.rpc == nil || run == nil {
		return
	}
	a.mu.Lock()
	rec := sentRecordOf(*run, body, messageRef)
	a.mu.Unlock()
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sentRecordTimeout)
	defer cancel()
	if err := a.rpc.Call(cctx, "sent.record", rec, nil); err != nil {
		a.logf("whatsapp agent: record sent for %s: %s", run.MessageID, scrubError(err))
	}
}
