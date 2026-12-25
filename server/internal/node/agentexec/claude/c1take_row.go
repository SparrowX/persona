package claude

import "github.com/nwverse/persona/server/internal/proto"

// TakeoverRowState classifies one session row's source kind and status into the
// Claude-takeover availability state the row carries. The session-row guards
// (forkable, assistant, live engine) stay in the node; this is the pure source
// decision. ok is false when the row contributes no takeover state and the
// caller must leave its capabilities untouched.
//
// A terminal writer is resumable only when this platform can stop it; a
// desktop or background claude is never resumed through takeover. An untagged
// ("") row is considered only once it is offline or interrupted; an active
// untagged row is left alone.
func TakeoverRowState(sourceKind, status string, canStopWriter bool) (state proto.ClaudeTakeover, ok bool) {
	state = proto.ClaudeTakeover{CanResume: true}
	switch sourceKind {
	case proto.SourceClaudeTerminal:
		state.Running = true
		if !canStopWriter {
			state.CanResume, state.Reason = false, proto.ClaudeTakeoverUnavailable
		}
		return state, true
	case proto.SourceClaudeDesktop:
		state.Running = status != proto.StatusOffline && status != proto.StatusInterrupted
		state.CanResume, state.Reason = false, proto.ClaudeTakeoverDesktop
		return state, true
	case proto.SourceClaudeBg:
		state.Running, state.CanResume, state.Reason = true, false, proto.ClaudeTakeoverUnavailable
		return state, true
	case "":
		if status != proto.StatusOffline && status != proto.StatusInterrupted {
			return proto.ClaudeTakeover{}, false
		}
		return state, true
	default:
		return proto.ClaudeTakeover{}, false
	}
}
