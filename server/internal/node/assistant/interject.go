package assistant

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/prompts"
)

// BackgroundTasksMinVersion returns the first Claude Code version whose stream-json control channel takes
// background_tasks (#3278).
func BackgroundTasksMinVersion() [3]int { return [3]int{2, 1, 139} }

// MidTurn reports whether a message to an assistant process comes in the middle of a turn: it is Claude on the CLI,
// busy answering, and not on its final message (#4883).
func MidTurn(agent string, busy, finalMessage bool) bool {
	return agent == "claude" && busy && !finalMessage
}

// Interjects reports whether a mid-turn message can also move foreground work to the background: it comes mid-turn
// and the Claude Code version supports background_tasks (#3278).
func Interjects(agent, claudeVersion string, busy, finalMessage bool) bool {
	return MidTurn(agent, busy, finalMessage) && termhost.VersionAtLeast(claudeVersion, BackgroundTasksMinVersion())
}

// InterjectNote builds the text block attached to a mid-turn message after the live snapshot: one sentence on what is
// going on before the next tool call, then answer it. background is true when foreground work is being moved to the
// background for it.
func InterjectNote(background bool) map[string]any {
	return map[string]any{"type": "text", "text": prompts.RenderInterject(prompts.Interject{Background: background})}
}
