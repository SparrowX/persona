package orcahost_test

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/proto"
)

// Every producer of orcawire.SessionCaps must keep the exact JSON wire bytes (absent or false)
// that the node decodes into proto.SessionCapabilities.
func TestSessionCapsWireBytes(t *testing.T) {
	openRow := func(agent string, opts *orcart.Options, caps []string) *orcawire.SessionRow {
		st := &orcart.Status{Capabilities: caps}
		row := &orcawire.SessionRow{}
		orcahost.ApplyRowCapsForTest(row, agent, opts, st)
		return row
	}
	boolPtr := func(v bool) *bool { return &v }
	samePtr := func(a, b *bool) bool {
		if a == nil || b == nil {
			return a == b
		}
		return *a == *b
	}

	tests := []struct {
		name      string
		caps      *orcawire.SessionCaps
		wantJSON  string
		wantModel *bool
		wantModes *bool
		wantEdit  *bool
		wantSend  *bool
		wantRw    bool
	}{
		{
			name:      "closed row from book",
			caps:      orca.ClosedRow(orca.Entry{Orca: "c1", Persona: "p1", Agent: "claude", Cwd: "/w/app"}).Capabilities,
			wantJSON:  `{"model":false,"modes":false,"queue_edit":false,"queue_send_now":false,"rewind":false}`,
			wantModel: boolPtr(false), wantModes: boolPtr(false), wantEdit: boolPtr(false), wantSend: boolPtr(false),
		},
		{
			name:     "open claude chat with full queue and rewind",
			caps:     openRow("claude", &orcart.Options{Rewind: true}, []string{orcart.CapChatRewind, orcart.CapChatQueue, orcart.CapChatQueueOrder}).Capabilities,
			wantJSON: `{"rewind":true}`,
			wantRw:   true,
		},
		{
			name:     "open codex chat with full queue and permission modes",
			caps:     openRow("codex", &orcart.Options{Rewind: true, InteractionMode: "default"}, []string{orcart.CapChatRewind, orcart.CapChatQueue, orcart.CapChatQueueOrder}).Capabilities,
			wantJSON: `{"permission_modes":["default","plan","auto","bypassPermissions"],"rewind":true}`,
			wantRw:   true,
		},
		{
			name:     "open chat on Orca without queue reorder",
			caps:     openRow("claude", &orcart.Options{Rewind: false}, []string{orcart.CapChatQueue}).Capabilities,
			wantJSON: `{"queue_edit":false,"rewind":false}`,
			wantEdit: boolPtr(false),
		},
		{
			name:     "open chat on Orca without queues",
			caps:     openRow("claude", &orcart.Options{Rewind: true}, []string{orcart.CapChatRewind}).Capabilities,
			wantJSON: `{"queue_edit":false,"queue_send_now":false,"rewind":true}`,
			wantEdit: boolPtr(false), wantSend: boolPtr(false), wantRw: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.caps)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if string(raw) != tc.wantJSON {
				t.Fatalf("wire JSON = %s, want %s", raw, tc.wantJSON)
			}

			var decoded proto.SessionCapabilities
			if err := json.Unmarshal(raw, &decoded); err != nil {
				t.Fatalf("unmarshal into proto.SessionCapabilities: %v", err)
			}
			if !samePtr(decoded.Model, tc.wantModel) || !samePtr(decoded.Modes, tc.wantModes) ||
				!samePtr(decoded.QueueEdit, tc.wantEdit) || !samePtr(decoded.QueueSendNow, tc.wantSend) ||
				decoded.Rewind == nil || *decoded.Rewind != tc.wantRw {
				t.Fatalf("decoded proto caps = %+v (raw %s)", decoded, raw)
			}

			var roundTrip orcawire.SessionCaps
			if err := json.Unmarshal(raw, &roundTrip); err != nil {
				t.Fatalf("round-trip unmarshal: %v", err)
			}
			reEncoded, err := json.Marshal(&roundTrip)
			if err != nil {
				t.Fatalf("round-trip marshal: %v", err)
			}
			if string(reEncoded) != tc.wantJSON {
				t.Fatalf("round-trip JSON = %s, want %s", reEncoded, tc.wantJSON)
			}
		})
	}
}
