package codexhome

import (
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/localpath"
)

// AssistantRolloutIn reports whether path lies inside home's sessions or
// archived_sessions directory after resolving existing symlinks and stripping
// Windows extended-length prefixes.
func AssistantRolloutIn(home, path string) bool {
	return scopeWithin(home, path) && (scopeWithin(filepath.Join(home, "sessions"), path) ||
		scopeWithin(filepath.Join(home, "archived_sessions"), path))
}

func scopeWithin(root, p string) bool {
	if p == "" {
		return false
	}
	rel, err := filepath.Rel(resolveScopePath(root), resolveScopePath(p))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func resolveScopePath(p string) string {
	return localpath.ResolveExisting(filepath.Clean(localpath.StripWinExtendedPath(p)), filepath.EvalSymlinks)
}
