package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/sharedelegation"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Following the defaults onto another kind of agent (docs/assistant/model-config.md "Handing off to another kind of
// agent"). A conversation that follows Model configuration on every message (the main conversation, the supervisors, a
// scheduled task's conversation, one Switch all models made follow) keeps its own agent when the defaults move to
// another kind of agent: Claude Code cannot resume a Codex session. With assistant.follow_defaults_across_agents on
// (off by default), such a conversation is handed off on its next message instead, through the conversation switch:
// the message waits in the switch's queue and goes as the new agent's first turn, and the new segment has no model of
// its own, so it keeps following the defaults' model on that launcher. A handoff never interrupts: a turn under way, a
// queue or another switch leaves it for a later message. One that fails or ends without taking over is not tried again
// for the same launcher for followHandoffRetry.

// followHandoffRetry is how long a failed handoff is not tried again for the same target launcher.
const followHandoffRetry = 30 * time.Minute

type followHandoffFailure struct {
	target string
	at     time.Time
}

// followHandoffs is the failed handoffs held back, by session id. The zero value is ready.
type followHandoffs struct {
	mu     sync.Mutex
	failed map[string]followHandoffFailure
}

func (f *followHandoffs) held(sid, target string, now time.Time) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	h, ok := f.failed[sid]
	return ok && h.target == target && now.Sub(h.at) < followHandoffRetry
}

// note records how a handoff of sid to target went: a failure holds that target back, a success forgets it.
func (f *followHandoffs) note(sid, target string, now time.Time, failed bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !failed {
		delete(f.failed, sid)
		return
	}
	if f.failed == nil {
		f.failed = map[string]followHandoffFailure{}
	}
	f.failed[sid] = followHandoffFailure{target: target, at: now}
}

// followAcrossAgents: assistant.follow_defaults_across_agents is on.
func (s *Service) followAcrossAgents(ctx context.Context) bool {
	v := s.settings(ctx).FollowDefaultsAcrossAgents
	return v != nil && *v
}

// followHandoffOn: a conversation on another kind of agent can be handed off to its defaults' launcher, which takes
// both the setting and conversation segments (a handoff is a segment switch). Switch all models and followHandoff ask
// the same question, so a conversation is never made to follow defaults it could not be handed off to (#30176 review).
func (s *Service) followHandoffOn(ctx context.Context) bool {
	return s.followAcrossAgents(ctx) && s.segmentsEnabled(ctx)
}

// FollowAcrossAgents tells Switch all models whether a conversation on another kind of agent can follow the defaults.
func (h modelsHost) FollowAcrossAgents(ctx context.Context) bool { return h.s.followHandoffOn(ctx) }

// followHandoff hands conversation sid on machine off to its defaults' launcher when they run another kind of agent
// than it does, and says whether it began; the message in p then waits in the switch's queue. It is only asked for a
// message that picked no model, in a conversation that follows the setting.
func (s *Service) followHandoff(ctx context.Context, machine, sid string, p map[string]any) bool {
	if !s.followHandoffOn(ctx) {
		return false
	}
	row, known := s.session(ctx, machine, sid)
	if !known || row.SourceKind == proto.SourceRuntime || proto.IsExternalLauncher(row.Launcher) {
		return false
	}
	b, err := s.models().ResolveModel(ctx, s.conversationModelPurpose(ctx, machine, sid))
	target, ok := strings.CutPrefix(b.Provider, "launcher.")
	if err != nil || !ok || target == "" || proto.IsExternalLauncher(target) || target == row.Launcher {
		return false
	}
	on := s.logicalExecutionMachine(ctx, machine, sid)
	own := models.AssistantKind(sessionEngineAgent(row))
	theirs := models.AssistantKind(s.models().LauncherAgent(models.WithUnhidden(ctx, target), on, target))
	text, _ := p["text"].(string)
	now := time.Now()
	if own == "" || theirs == "" || own == theirs || !sharedelegation.HasOwnerMessageContent(text, p["images"]) ||
		s.logical.handoffs.held(sid, target, now) {
		return false
	}
	epoch := int64(1)
	if st, ok := s.store().(logicalConversationStore); ok {
		c, err := st.LogicalConversation(ctx, machine, sid)
		switch {
		case err != nil:
			return false
		case c != nil && c.Switch != nil:
			return false // another switch: try on a later message
		case c != nil:
			epoch = c.Epoch
		}
	}
	_, err = s.beginLogicalSwitch(ctx, machine, sid, logicalSwitchRequest{OperationID: "follow-defaults-" + randomHex(12),
		ExpectedEpoch: epoch, MachineID: on, Launcher: target, Model: b.Model, Effort: b.Effort, FollowsDefault: true})
	switch {
	case isLogicalRefusal(err, "busy") || errors.Is(err, db.ErrConversationSwitchBusy):
		s.logf("[%s] %s: busy, handing it off to %s on a later message", machine, short(sid), target)
		return false
	case err != nil:
		s.logical.handoffs.note(sid, target, now, true)
		s.logf("assistant: %s keeps its agent: handing it off to %s failed: %v", short(sid), target, err)
		return false
	}
	s.logical.handoffs.note(sid, target, now, false)
	s.logf("[%s] %s follows the defaults onto %s: handed off with this message", machine, short(sid), target)
	return true
}

// followHandoffEnded holds back a handoff for the defaults that ended without taking over: the conversation stays on
// its agent, where its queued messages go.
func (s *Service) followHandoffEnded(c *db.LogicalConversation, op *db.ConversationSwitch, reason string) {
	var p logicalSwitchRequest
	if c == nil || op == nil || json.Unmarshal(op.Request, &p) != nil || !p.FollowsDefault {
		return
	}
	s.logical.handoffs.note(c.SessionID, p.Launcher, time.Now(), true)
	s.logf("assistant: %s keeps its agent: handing it off to %s ended: %s", short(c.SessionID), p.Launcher, strings.TrimSpace(reason))
}
