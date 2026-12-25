// Wave 12-3b Claude start argument assembly that needs no Node state beyond
// a prompt-file writer: the one system-layer text is passed inline or through
// a file for Windows command-line length limits.
package assistant

import (
	"fmt"

	"github.com/nwverse/persona/server/internal/node/nodekit"
)

// AppendSystemPromptArgs appends the single system-layer prompt flag to args.
// isolated guests/visitors never load owner source settings, so an empty
// prompt or an isolated process contributes nothing. On Windows a prompt
// longer than the inline limit is written to a task instruction file through
// writeFile and passed by path.
func AppendSystemPromptArgs(args []string, goos, system string, isolated bool, writeFile func(string) (string, error)) ([]string, error) {
	if system == "" || isolated {
		return args, nil
	}
	if goos == "windows" && len(system) > nodekit.WindowsInlinePromptMax {
		path, err := writeFile(system)
		if err != nil {
			return args, fmt.Errorf("write Claude system prompt file: %w", err)
		}
		return append(args, "--append-system-prompt-file", path), nil
	}
	return append(args, "--append-system-prompt", system), nil
}
