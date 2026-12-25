package node

import (
	"context"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/proto"
)

// claudeStartAuthOf asks whether a start's launcher/profile is signed in; tests replace it because the probe depends
// on the machine's installed and signed-in Claude Code (#23212).
var claudeStartAuthOf = (*Node).claudeAuthStatusWith

// claudeStartSignInRefusal enforces the pre-start signed-in gate for terminal Claude launches. The fail-open decision
// and refusal wording live in claude.StartSignInRefusal; this shell adapts the Node auth probe and refusal payload.
func (n *Node) claudeStartSignInRefusal(
	ctx context.Context,
	launcher string,
	execution modelExecution,
) error {
	opts := claudeAuthOpts{}
	if execution.ConfigDir != "" {
		opts.configDir = execution.ConfigDir
	}
	status, err := claudeStartAuthOf(n, ctx, launcher, opts)
	message, names, refused := claude.StartSignInRefusal(status, err, launcher, execution.launcherGuessed, n.claudeLauncherNames)
	if !refused {
		return nil
	}

	data := map[string]any{"launcher": launcher, "retryable": false}
	if execution.ConfigDir != "" {
		data["config_dir"] = execution.ConfigDir
	}
	if execution.launcherGuessed {
		data["launcher_guessed"], data["launchers"] = true, names
	}
	return refusal(proto.CodeClaudeNotLoggedIn, message, data)
}
