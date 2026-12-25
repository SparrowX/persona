package schedule

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type autonomyTestHost struct {
	Host
	base   *platformtest.FakeBase
	models *models.Component
	items  []proto.Item
}

func (h *autonomyTestHost) Hello(ctx context.Context) assistantwire.Hello { return h.base.Hello(ctx) }
func (h *autonomyTestHost) Logf(format string, args ...any)               { h.base.Logf(format, args...) }
func (h *autonomyTestHost) Models() *models.Component                     { return h.models }

func (h *autonomyTestHost) ActiveExternalWatchWake(string, string, time.Time) (assistantwire.ExternalWatchID, bool) {
	return "", false
}
func (h *autonomyTestHost) HandedOver(string) bool   { return false }
func (h *autonomyTestHost) IsInboxAgent(string) bool { return false }
func (h *autonomyTestHost) IsInboxModelCall(context.Context, string, string, string) bool {
	return false
}
func (h *autonomyTestHost) IsGuest(context.Context, string, string) bool { return false }
func (h *autonomyTestHost) LastTurnItems(context.Context, string, string) ([]proto.Item, bool) {
	return h.items, true
}
func (h *autonomyTestHost) Call(_ context.Context, _, method string, _ any, out any) error {
	if method == assistantwire.DeviceSessionItems && out != nil {
		raw, err := json.Marshal(map[string]any{"items": h.items})
		if err != nil {
			return err
		}
		return json.Unmarshal(raw, out)
	}
	return nil
}

type modelsTestHost struct {
	models.Host
	base *platformtest.FakeBase
}

func (h *modelsTestHost) Store() platform.Store { return h.base.Store() }

func newAutonomyHost(t *testing.T, internalFleetAutonomy bool) *autonomyTestHost {
	t.Helper()
	b := platformtest.NewBase(t)
	b.SetHello(assistantwire.Hello{Assistant: assistantwire.Placement{InternalFleetAutonomy: internalFleetAutonomy}})
	return &autonomyTestHost{
		base:   b,
		models: models.New(&modelsTestHost{base: b}),
		items:  []proto.Item{{Role: "user", Kind: proto.KindText, Text: "Please set up this check"}},
	}
}

func TestIsUnattendedAfterRestart(t *testing.T) {
	for _, kind := range []string{proto.SourcePatrol, proto.SourceFollowup} {
		t.Run(kind, func(t *testing.T) {
			h := newAutonomyHost(t, true)
			h.items = []proto.Item{
				{Role: "user", Kind: proto.KindText, Text: "Update dependencies", Source: &proto.MessageSource{Kind: kind}},
				{Role: "assistant", Kind: proto.KindToolUse, ToolName: "mcp__persona__task_plan"},
			}
			c := New(h) // Only the conversation survived the restart.
			if !c.IsUnattended(t.Context(), "box", "chat-1") {
				t.Fatal("a scheduled turn became attended when the hub forgot the round")
			}
			h.items = append(h.items, proto.Item{Role: "user", Kind: proto.KindText, Text: "Also update the linter", ClientMsgID: "m-1"})
			if c.IsUnattended(t.Context(), "box", "chat-1") {
				t.Fatal("the owner's next turn inherited the scheduled turn's restrictions")
			}
		})
	}
}
