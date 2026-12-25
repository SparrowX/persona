package assistant

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// Wave 12-2 segment fence, receipt and launcher-resolution decisions. The
// node root keeps the state store, execution locks and map mutation; these
// rules run behind the W122Segment* ports.

// W122SegmentEpochState is the portable fence projection of a session state.
type W122SegmentEpochState struct {
	minEpoch       int64
	retiredAtEpoch int64
}

// NewW122SegmentEpochState builds the fence projection.
func NewW122SegmentEpochState(minEpoch, retiredAtEpoch int64) W122SegmentEpochState {
	return W122SegmentEpochState{minEpoch: minEpoch, retiredAtEpoch: retiredAtEpoch}
}

// MinEpoch returns the smallest epoch a call may name.
func (s W122SegmentEpochState) MinEpoch() int64 { return s.minEpoch }

// RetiredAtEpoch returns the epoch of the last retirement.
func (s W122SegmentEpochState) RetiredAtEpoch() int64 { return s.retiredAtEpoch }

// W122SegmentRefusalDeps constructs the node's coded refusal.
type W122SegmentRefusalDeps interface {
	W122SegmentRefusal(code, message string) error
}

// W122SegmentEpochStateDeps reads the session fence and builds refusals.
type W122SegmentEpochStateDeps interface {
	W122SegmentRefusalDeps
	W122SegmentStateGet(id string) W122SegmentState
}

// W122SegmentEpochRefusalState applies the monotonic segment fence (#18578)
// to an already loaded state snapshot.
func W122SegmentEpochRefusalState(d W122SegmentRefusalDeps, ctx context.Context, st W122SegmentEpochState, epoch int64, restore bool) error {
	if epoch <= 0 {
		return nil
	}
	if assistant.Stale(epoch, st.MinEpoch(), st.RetiredAtEpoch(), restore) {
		return d.W122SegmentRefusal("conversation_retired", i18n.T(i18n.From(ctx), "rpc-errors.conversation_retired"))
	}
	return nil
}

// W122SegmentEpochRefusal loads the session fence and applies it.
func W122SegmentEpochRefusal(d W122SegmentEpochStateDeps, ctx context.Context, id string, epoch int64, restore bool) error {
	if epoch <= 0 || id == "" {
		return nil
	}
	st := d.W122SegmentStateGet(id)
	if !st.Found() {
		return nil
	}
	return W122SegmentEpochRefusalState(d, ctx, st.Epoch(), epoch, restore)
}

// W122SegmentSendRefusal applies the fence to a send naming its segment epoch.
func W122SegmentSendRefusal(d W122SegmentEpochStateDeps, ctx context.Context, params json.RawMessage) error {
	var p struct {
		SessionID    string `json:"session_id"`
		SegmentEpoch any    `json:"segment_epoch"`
	}
	if len(params) == 0 || json.Unmarshal(params, &p) != nil {
		return nil
	}
	return W122SegmentEpochRefusal(d, ctx, p.SessionID, SegmentEpochParam(p.SegmentEpoch), false)
}

// W122SegmentMissingGeneration reports that a prepared segment wrote no
// durable generation.
func W122SegmentMissingGeneration(d W122SegmentRefusalDeps, ctx context.Context) error {
	return d.W122SegmentRefusal("missing_generation", i18n.T(i18n.From(ctx), "assistant-conversation_segments.missing_generation"))
}

// W122SegmentShellDeps resolves a shell launcher's engine.
type W122SegmentShellDeps interface {
	W122CodexArgv(launcher string) ([]string, bool)
	W122LauncherProbe(ctx context.Context, launcher string) (proto.LauncherDetail, error)
	W122KnownLauncher(ctx context.Context, name string) bool
	W122AgentKind(name, given string) string
}

// W122SegmentShellAgent resolves the engine of a non-runtime launcher, failing
// closed (empty agent) for unrecognized names while discovered wrappers stay
// switchable after a failed probe.
func W122SegmentShellAgent(d W122SegmentShellDeps, ctx context.Context, launcher string) string {
	if _, ok := d.W122CodexArgv(launcher); ok {
		return "codex"
	}
	if detail, _ := d.W122LauncherProbe(ctx, launcher); detail.Agent != "" {
		return detail.Agent
	}
	if !d.W122KnownLauncher(ctx, launcher) {
		return ""
	}
	if _, ok := d.W122CodexArgv(launcher); ok {
		return "codex"
	}
	return d.W122AgentKind(launcher, "")
}
