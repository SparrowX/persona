package claude

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
)

// ApplyPowerShellSettingsPolicy changes only the session settings overlay so
// Claude Code runs its shell tools through PowerShell. The user's profile
// files stay untouched. settings is the typed JSON document boundary
// (json.RawMessage values, as everywhere in this execution domain): the
// caller validates and extracts PATH here, and this owns the path decision.
//
// The existing env.PATH entry is removed (case-insensitively) and replaced with
// the resolved PowerShell-aware PATH; defaultShell is pinned to powershell and
// the tool-use env flag is set.
func ApplyPowerShellSettingsPolicy(settings map[string]json.RawMessage, pwsh string) error {
	var env map[string]json.RawMessage
	if raw, ok := settings["env"]; ok && len(raw) > 0 {
		if err := json.Unmarshal(raw, &env); err != nil {
			return errors.New("Claude settings.env must be an object")
		}
	}
	if env == nil {
		env = map[string]json.RawMessage{}
	}
	settingsPath, hasSettingsPath := "", false
	for key, value := range env {
		if strings.EqualFold(key, "PATH") {
			var path string
			if err := json.Unmarshal(value, &path); err != nil {
				return errors.New("Claude settings PATH must be a string")
			}
			settingsPath, hasSettingsPath = path, true
			delete(env, key)
		}
	}
	toolEnv, err := json.Marshal("1")
	if err != nil {
		return err
	}
	env[PowerShellToolEnv] = toolEnv
	pathValue, err := json.Marshal(resolvePowerShellPath(settingsPath, os.Getenv("PATH"), pwsh, hasSettingsPath))
	if err != nil {
		return err
	}
	env["PATH"] = pathValue
	envRaw, err := json.Marshal(env)
	if err != nil {
		return err
	}
	settings["env"] = envRaw
	shellRaw, err := json.Marshal("powershell")
	if err != nil {
		return err
	}
	settings["defaultShell"] = shellRaw
	return nil
}

// ApplyPowerShellStartSettingsForLauncher reports whether a start with launcher
// should overlay Persona's PowerShell settings file. An opaque unmanaged or
// local wrapper owns its settings/auth and receives PowerShell preference only
// via process environment, never a replaced settings file.
func ApplyPowerShellStartSettingsForLauncher(launcher string, managed, local bool) bool {
	return !((!managed || local) && launcher != "" && launcher != "claude")
}
