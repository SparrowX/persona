package local

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/host"
)

// ErrNoHoldingSpace reports that no workspace on the host contains the requested directory.
var ErrNoHoldingSpace = errors.New("no workspace holds this directory")

// SpaceCandidate attributes a workspace ID to a directory, optionally marked as a foreground fallback.
type SpaceCandidate struct {
	workspace string
	cwd       string
	fallback  bool
}

// NewSpaceCandidate constructs a SpaceCandidate from its workspace ID, directory, and fallback flag.
func NewSpaceCandidate(workspace, cwd string, fallback bool) SpaceCandidate {
	return SpaceCandidate{workspace: workspace, cwd: cwd, fallback: fallback}
}

// Workspace returns the candidate's workspace identifier.
func (c SpaceCandidate) Workspace() string { return c.workspace }

// Cwd returns the candidate's directory (canonicalized when returned by SelectHoldingSpace).
func (c SpaceCandidate) Cwd() string { return c.cwd }

// Fallback reports whether the candidate came from a transient foreground directory.
func (c SpaceCandidate) Fallback() bool { return c.fallback }

// SelectHoldingSpace returns the deepest candidate containing dir, preferring stable directories over fallbacks.
func SelectHoldingSpace(dir string, dirs []SpaceCandidate) (SpaceCandidate, error) {
	d := realPath(filepath.Clean(dir))
	best, depth := SpaceCandidate{}, -1
	// A foreground process may cd elsewhere: use those directories only if no stable directory matches.
	for _, fallback := range []bool{false, true} {
		for _, s := range dirs {
			if s.fallback != fallback || s.cwd == "" {
				continue
			}
			if c := realPath(filepath.Clean(s.cwd)); Within(d, c) && len(c) > depth {
				best, depth = s, len(c)
				best.cwd = c
			}
		}
		if best.workspace != "" {
			break
		}
	}
	if best.workspace == "" {
		return SpaceCandidate{}, fmt.Errorf("%s 不在这台电脑的任何工作区里: %w", dir, ErrNoHoldingSpace)
	}
	return best, nil
}

// HostHoldingSpace resolves workspace directory candidates from directorySpaces (when provided and supported)
// or falls back to h.Snapshot / host.Launcher.Spaces, then selects the deepest holding space for dir.
func HostHoldingSpace(ctx context.Context, h host.Host, dir string, directorySpaces func(context.Context) ([]SpaceCandidate, bool, error), unsupported func(host.Host) error) (SpaceCandidate, error) {
	var dirs []SpaceCandidate
	if directorySpaces != nil {
		if custom, ok, err := directorySpaces(ctx); ok {
			if err != nil {
				return SpaceCandidate{}, err
			}
			return SelectHoldingSpace(dir, custom)
		}
	}
	// A full layout fills workspace directories from agreeing panes; herdr's workspace.list can omit them.
	// Keep Spaces as the fallback when the snapshot is unavailable or has no spaces.
	var spaces []host.Space
	layout, snapshotErr := h.Snapshot(ctx)
	if snapshotErr == nil && layout != nil && len(layout.Spaces) > 0 {
		spaces = layout.Spaces
	} else if l, ok := h.(host.Launcher); ok {
		var err error
		spaces, err = l.Spaces(ctx)
		if err != nil {
			return SpaceCandidate{}, err
		}
	} else {
		return SpaceCandidate{}, unsupported(h)
	}
	for _, s := range spaces {
		dirs = append(dirs, SpaceCandidate{workspace: s.ID, cwd: s.Cwd})
	}
	return SelectHoldingSpace(dir, dirs)
}
