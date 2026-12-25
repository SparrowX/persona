package assistant

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	execassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
)

// PrepareProfile creates the selected profile and serializes the first-start
// seed for all conversations using the same launcher. A nonempty existing
// profile is left alone. An empty one is retried: it has no local rules or
// other user state, and may be left by an earlier failed start.
func PrepareProfile(
	mu *sync.Mutex,
	configPath, defaultDir, legacyDir string,
	configDirs []string,
	readSettings func(dir string) (map[string]any, string, error),
	write func(path string, body []byte) error,
	logf func(format string, args ...any),
) error {
	mu.Lock()
	defer mu.Unlock()
	_, statErr := os.Stat(configPath)
	created := errors.Is(statErr, os.ErrNotExist)
	if err := os.MkdirAll(configPath, 0o700); err != nil {
		return err
	}
	if !created {
		entries, err := os.ReadDir(configPath)
		if err != nil {
			return err
		}
		if len(entries) != 0 {
			return nil
		}
	}
	if err := seedBypassHook(configPath, defaultDir, legacyDir, configDirs, readSettings, write, logf); err != nil {
		if created {
			_ = os.Remove(configPath) // empty after a failed atomic write: the next start can claim it again
		}
		return err // abort this start; a later one retries instead of running unprotected and making the profile nonempty
	}
	return nil
}

// seedBypassHook gives a newly created assistant profile the extension's
// existing opt-in entry before Claude reads hooks at first startup.
//
// Nonempty existing profiles never come here (PrepareProfile). No readable
// source entry means no file. The default directory and ~/.claude are
// authoritative: an unreadable one aborts the start when no later source
// supplies the tagged opt-in. An unrelated profile or session directory is
// logged and skipped instead, so its unrelated typo cannot block every new
// profile. Only the tagged entries are copied: other hooks, credentials, modes
// and settings stay out of the private profile, and the source file is not
// changed.
func seedBypassHook(
	configPath, defaultDir, legacyDir string,
	configDirs []string,
	readSettings func(dir string) (map[string]any, string, error),
	write func(path string, body []byte) error,
	logf func(format string, args ...any),
) error {
	if readSettings == nil {
		readSettings = readProfileSettings
	}
	if write == nil {
		write = writeFileAtomic
	}
	var sourceReadErr error
	for _, dir := range configDirs {
		settings, path, err := readSettings(dir)
		if err != nil {
			if dir != defaultDir && dir != legacyDir {
				if logf != nil {
					logf("assistant profile seed: ignoring unrelated source %s: %v", path, err)
				}
				continue
			}
			if sourceReadErr == nil {
				sourceReadErr = err
			}
			continue
		}
		groups := taggedBypassGroups(settings)
		if len(groups) == 0 {
			continue
		}
		body, err := json.MarshalIndent(map[string]any{
			"hooks": map[string]any{"PermissionRequest": groups},
		}, "", "  ")
		if err != nil {
			return err
		}
		return write(filepath.Join(configPath, "settings.json"), append(body, '\n'))
	}
	return sourceReadErr
}

func readProfileSettings(dir string) (map[string]any, string, error) {
	path := filepath.Join(dir, "settings.json")
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, path, err
	}
	settings := map[string]any{}
	if len(b) > 0 {
		if err := json.Unmarshal(b, &settings); err != nil {
			return nil, path, fmt.Errorf("%s is not valid JSON: %w", path, err)
		}
	}
	return settings, path, nil
}

// taggedBypassGroups clones only the groups and entries belonging to the
// extension. A user's unrelated hook beside one in the same matcher group is
// neither copied nor removed from the source.
func taggedBypassGroups(settings map[string]any) []any {
	hooks, _ := settings["hooks"].(map[string]any)
	groups, _ := hooks["PermissionRequest"].([]any)
	var out []any
	for _, raw := range groups {
		group, _ := raw.(map[string]any)
		entries, _ := group["hooks"].([]any)
		var owned []any
		for _, rawEntry := range entries {
			entry, _ := rawEntry.(map[string]any)
			command, _ := entry["command"].(string)
			if execassistant.IsBypassHookCommand(command) {
				owned = append(owned, rawEntry)
			}
		}
		if len(owned) == 0 {
			continue
		}
		clone := make(map[string]any, len(group))
		for key, value := range group {
			clone[key] = value
		}
		clone["hooks"] = owned
		out = append(out, clone)
	}
	return out
}
