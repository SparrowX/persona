package assistant

import (
	"context"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	_ models.DirectionLeadHost  = modelsHost{}
	_ models.DirectionLeadsHost = modelsHost{}
)

// DirectionLeads lists the direction leads (Settings.Leaders without the main conversation), in the user's order.
func (h modelsHost) DirectionLeads(ctx context.Context) []string {
	cfg := h.s.settings(ctx)
	out := make([]string, 0, len(cfg.Leaders))
	for _, id := range cfg.Leaders {
		if id != "" && id != cfg.Main && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// IsDirectionLead tells the direction pins (models/direction_pins.go) whether sid is a direction lead.
func (h modelsHost) IsDirectionLead(ctx context.Context, sid string) bool {
	return h.s.isLeader(ctx, sid)
}

// taskPinDirection is the direction lead plan task t is for, whose pin its start follows: its own direction, else the
// direction it counts against (taskDirection) when that is a lead; "" for neither.
func (s *Service) taskPinDirection(ctx context.Context, t *PlanTask) string {
	if id := strings.TrimSpace(t.DirectionID); id != "" {
		return id
	}
	if id := s.taskDirection(ctx, t); s.isLeader(ctx, id) {
		return id
	}
	return ""
}

// callerDirection is the direction lead an Agent started by conversation self is for: self, when it is a lead.
func (s *Service) callerDirection(ctx context.Context, self string) string {
	if s.isLeader(ctx, self) {
		return self
	}
	return ""
}

// leadPinPick is the pick a direction lead's message runs on when it picked no model: its pin, when the conversation
// has no model of its own and the pin runs the same kind of agent it already runs. Another kind keeps the lead's own
// agent: moving it would take a handoff, which pins do not do.
func (s *Service) leadPinPick(ctx context.Context, machine, sid string) (models.ModelPick, bool) {
	if !s.isLeader(ctx, sid) {
		return models.ModelPick{}, false
	}
	l, model, effort, ok := s.models().DirectionPinLauncher(ctx, sid)
	if !ok {
		return models.ModelPick{}, false
	}
	if _, own, err := s.models().ReadModelPick(ctx, machine, sid); err != nil || own {
		return models.ModelPick{}, false
	}
	row, known := s.session(ctx, machine, sid)
	if !known || row.SourceKind == proto.SourceRuntime || proto.IsExternalLauncher(row.Launcher) {
		return models.ModelPick{}, false
	}
	own := models.AssistantKind(sessionEngineAgent(row))
	pinned := models.AssistantKind(s.models().LauncherAgent(ctx, s.logicalExecutionMachine(ctx, machine, sid), l))
	if own == "" || own != pinned {
		return models.ModelPick{}, false
	}
	return models.ModelPick{MachineID: machine, Launcher: l, Model: model, Effort: effort}, true
}
