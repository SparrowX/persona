package light

import (
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/proto"
)

// livePane is the node's view of a family pane that may still be writing a session file.
type livePane struct {
	Dir     string
	Session string
	Seen    time.Time
}

// DiskWrittenByLivePane reports whether an omp pane the node knows only by its fallback id runs in the session's
// directory, so its file may be the one omp is still writing (no extension, no herdr integration: nothing says which
// session). The session the pane last reported (before its id went missing again) is hidden; so is a file written
// since the pane was first seen; a pane from before this node started hides the directory's rows, and getting them
// back when the pane goes beats resuming into a second omp. Directories are compared as physical paths, so a pane
// opened through a symlink still matches the file's directory.
func DiskWrittenByLivePane(s DiskSession, panes []LivePane) bool {
	if s.Cwd == "" || len(panes) == 0 {
		return false
	}
	eval := func(p string) (string, error) { return filepath.EvalSymlinks(p) }
	cwd := localpath.ResolveExisting(filepath.Clean(s.Cwd), eval)
	for _, p := range panes {
		if p.Dir == "" {
			continue
		}
		if localpath.ResolveExisting(filepath.Clean(p.Dir), eval) != cwd {
			continue
		}
		if s.ID == p.Session || p.Seen.IsZero() || !s.Modified.Before(p.Seen.Add(-2*time.Second)) {
			return true
		}
	}
	return false
}

// OfflineSessionRow maps a stopped disk session to the offline session row the list wants.
func OfflineSessionRow(d DiskSession) proto.Session {
	return proto.Session{
		SessionID: d.ID, Agent: AgentOmp, Launcher: AgentOmp, Status: proto.StatusOffline,
		Title: d.Title, Cwd: d.Cwd, UpdatedAt: d.Modified, Rev: d.Modified.UnixMilli(),
	}
}
