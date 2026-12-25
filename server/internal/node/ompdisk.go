package node

// OMP's stopped-session disk scan. The parsing, caching and bounded scan live in
// server/internal/node/agentexec/light (disk.go); this file keeps the node-owned cache field and the rules that need the
// live pane map (a file a live omp pane may still be writing is hidden).

import (
	"path/filepath"

	light "github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/proto"
)

// omps is this node's scan state, made on first use (tests build Nodes by hand).
func (n *Node) omps() *light.DiskStore {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.ompDisk == nil {
		n.ompDisk = light.NewDiskStore()
	}
	return n.ompDisk
}

// ompSessions returns the recent stopped sessions, newest first: cached for the disk scan TTL, and a scan that runs
// out of time keeps the last result.
func (n *Node) ompSessions() []light.DiskSession {
	dir := filepath.Join(light.AgentDir(n.home), "sessions")
	return n.omps().Sessions(dir)
}

// ompDiskSession is the recent session id on disk, live or not.
func (n *Node) ompDiskSession(id string) (light.DiskSession, bool) {
	if id == "" {
		return light.DiskSession{}, false
	}
	for _, s := range n.ompSessions() {
		if s.ID == id {
			return s, true
		}
	}
	return light.DiskSession{}, false
}

// ompSession is the stopped session id, false when it is not one of the recent ones (a live session has a row of its
// own and is not listed from disk), or when a live family pane may be writing its file.
func (n *Node) ompSession(id string) (light.DiskSession, bool) {
	if _, live := n.agent(id); id == "" || live {
		return light.DiskSession{}, false
	}
	s, ok := n.ompDiskSession(id)
	if !ok || n.ompDiskWrittenByLivePane(s) {
		return light.DiskSession{}, false
	}
	return s, true
}

// ompDiskWrittenByLivePane: an omp pane the node knows only by its fallback id runs in the session's directory, so its
// file may be the one that omp is still writing (no extension, no herdr integration: nothing says which session).
// The session the pane last reported (before its id went missing again) is hidden; so is a file written since the
// pane was first seen; a pane from before this node started hides the directory's rows, and getting them back when
// the pane goes beats resuming into a second omp. Directories are compared as physical paths, so a pane opened
// through a symlink still matches the file's directory.
func (n *Node) ompDiskWrittenByLivePane(s light.DiskSession) bool {
	panes := n.ompFallbackPanes()
	if len(panes) == 0 {
		return false
	}
	live := make([]light.LivePane, len(panes))
	for i, p := range panes {
		live[i] = light.LivePane{Dir: p.cwd, Session: p.session, Seen: p.seen}
	}
	return light.DiskWrittenByLivePane(s, live)
}

// ompOfflineRows are the stopped sessions no live row covers, as the list wants them.
func (n *Node) ompOfflineRows(seen map[string]bool) []proto.Session {
	var out []proto.Session
	for _, d := range n.ompSessions() {
		if seen[d.ID] || d.ID == "" || n.ompDiskWrittenByLivePane(d) {
			continue // a live row covers it, or a live pane may be writing it
		}
		out = append(out, light.OfflineSessionRow(d))
	}
	return out
}
