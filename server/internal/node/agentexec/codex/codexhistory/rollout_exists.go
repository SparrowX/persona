package codexhistory

import (
	"errors"
	"os"
)

// KeepExistingRollout resolves a known rollout path through resolve and
// returns the resolved path. When the rollout is gone (os.ErrNotExist) it
// returns "" so the caller drops the path. Any other resolution error leaves
// the path unchanged: the registry keeps a path once known, and a transient
// resolver failure must not discard it.
func KeepExistingRollout(path string, resolve func(path string) (string, error)) string {
	if path == "" {
		return ""
	}
	resolved, err := resolve(path)
	if err == nil {
		return resolved
	}
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	return path
}
