package usagequota

import (
	"slices"
	"strings"
)

// Claude probe subprocess environment. The node root seeds the inherited
// environment through its desktop-seeding port (which strips variables that
// would make the child look like another Claude/assistant process); this pure
// core removes the probe's own Claude/entrypoint/config variables and appends
// the explicit CLAUDE_CONFIG_DIR for a non-default config directory.
//
// On macOS, Claude Code derives the Keychain service name from CLAUDE_CONFIG_DIR
// whenever that variable is set, so explicitly setting CLAUDE_CONFIG_DIR=~/.claude
// misses the default Keychain login. The root therefore passes "" for the
// default ~/.claude directory unless the node's own inherited
// CLAUDE_CONFIG_DIR points at that same directory.
func ClaudeUsageEnv(base []string, configDir string) []string {
	env := slices.DeleteFunc(slices.Clone(base), func(kv string) bool {
		key, _, _ := strings.Cut(kv, "=")
		for _, clear := range claudeUsageClearedEnvKeys {
			if key == clear {
				return true
			}
		}
		return false
	})
	if configDir != "" {
		env = append(env, "CLAUDE_CONFIG_DIR="+configDir)
	}
	return env
}

var claudeUsageClearedEnvKeys = []string{
	"CLAUDECODE",
	"CLAUDE_CODE_ENTRYPOINT",
	"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC",
	"CLAUDE_CONFIG_DIR",
}
