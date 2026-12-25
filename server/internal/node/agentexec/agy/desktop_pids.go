package agy

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
)

// DesktopDataRootsFor returns the Antigravity Desktop / IDE data directories
// under ANTIGRAVITY_APP_DATA_DIR (when set), or ~/.gemini/antigravity and
// ~/.gemini/antigravity-ide under home.
func DesktopDataRootsFor(home string) []string {
	if dir := strings.TrimSpace(os.Getenv("ANTIGRAVITY_APP_DATA_DIR")); dir != "" {
		return []string{dir}
	}
	if home == "" {
		return nil
	}
	return []string{
		filepath.Join(home, ".gemini", "antigravity"),
		filepath.Join(home, ".gemini", "antigravity-ide"),
	}
}

// ReadDesktopHubPIDs reads the local Antigravity Desktop / IDE daemon
// descriptors under ANTIGRAVITY_APP_DATA_DIR (when set), or
// ~/.gemini/antigravity and ~/.gemini/antigravity-ide, using the same
// ownership, permission, size, and filename invariants as the desktop
// companion.
func ReadDesktopHubPIDs(home string, alive func(pid, port int) bool) []int {
	if alive == nil {
		return nil
	}
	roots := DesktopDataRootsFor(home)
	if len(roots) == 0 {
		return nil
	}
	var pids []int
	for _, root := range roots {
		dir := filepath.Join(root, "daemon")
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			name := entry.Name()
			if !strings.HasPrefix(name, "hub_") || !strings.HasSuffix(name, ".json") {
				continue
			}
			path := filepath.Join(dir, name)
			info, err := os.Lstat(path)
			if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 16384 {
				continue
			}
			if !DesktopFileOwnedByCurrentUser(info) {
				continue
			}
			raw, ok := panebind.ReadHubFileBytes(path, info, os.SameFile, DesktopFileOwnedByCurrentUser)
			if !ok {
				continue
			}
			var hub struct {
				PID       int    `json:"pid"`
				HTTPPort  int    `json:"httpPort"`
				CSRFToken string `json:"csrfToken"`
			}
			if json.Unmarshal(raw, &hub) != nil {
				continue
			}
			if hub.PID <= 1 || hub.HTTPPort < 1 || hub.HTTPPort > 65535 || strings.TrimSpace(hub.CSRFToken) == "" {
				continue
			}
			if name != fmt.Sprintf("hub_%d.json", hub.HTTPPort) {
				continue
			}
			if !alive(hub.PID, hub.HTTPPort) {
				continue
			}
			pids = append(pids, hub.PID)
		}
	}
	return cleanDesktopHostPIDs(pids, os.Getpid())
}

func cleanDesktopHostPIDs(pids []int, self int) []int {
	if len(pids) == 0 {
		return nil
	}
	out := make([]int, 0, min(len(pids), 16))
	for _, pid := range pids {
		if pid <= 1 || pid == self || slices.Contains(out, pid) {
			continue
		}
		out = append(out, pid)
		if len(out) >= 16 {
			break
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
