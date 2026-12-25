package peer

import (
	"path/filepath"
	"strings"
)

// ArgvHasPersonaHooks reports whether a Claude process command line loads
// Persona's managed hooks directory or settings file under baseDir.
// sameDir compares two directory paths for filesystem identity.
func ArgvHasPersonaHooks(args []string, baseDir string, sameDir func(a, b string) bool) bool {
	if len(args) == 0 || baseDir == "" || sameDir == nil {
		return false
	}
	claudeHooksDir := filepath.Join(baseDir, "claude-hooks")
	assistantHooksDir := filepath.Join(baseDir, "assistant-hooks")
	claudeSettingsPath := filepath.Join(baseDir, "claude-settings.json")
	assistantSettingsPath := filepath.Join(baseDir, "assistant-settings.json")
	launcherSettingsDir := filepath.Join(baseDir, "launcher-settings")
	matchPath := func(got, want string) bool {
		if got == "" || want == "" {
			return false
		}
		if sameDir(got, want) {
			return true
		}
		return sameDir(filepath.Dir(filepath.Clean(got)), filepath.Dir(filepath.Clean(want))) &&
			filepath.Base(filepath.Clean(got)) == filepath.Base(filepath.Clean(want))
	}
	matchHooksDir := func(p string) bool {
		return matchPath(p, claudeHooksDir) || matchPath(p, assistantHooksDir)
	}
	matchSettings := func(p string) bool {
		return matchPath(p, claudeSettingsPath) || matchPath(p, assistantSettingsPath) ||
			(sameDir(filepath.Dir(p), launcherSettingsDir) && strings.HasPrefix(filepath.Base(p), "readonly-"))
	}
	for i, a := range args {
		switch {
		case a == "--":
			return false
		case a == "--plugin-dir" && i+1 < len(args):
			if matchHooksDir(args[i+1]) {
				return true
			}
		case strings.HasPrefix(a, "--plugin-dir="):
			if matchHooksDir(strings.TrimPrefix(a, "--plugin-dir=")) {
				return true
			}
		case a == "--settings" && i+1 < len(args):
			if matchSettings(args[i+1]) {
				return true
			}
		case strings.HasPrefix(a, "--settings="):
			if matchSettings(strings.TrimPrefix(a, "--settings=")) {
				return true
			}
		}
	}
	return false
}
