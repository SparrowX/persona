package node

import (
	"cmp"
	"context"
	"errors"
	"sync"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/usagemeter/sessionusage"
)

func init() { nodeRPC(proto.MethodSessionUsage, (*Node).sessionUsage) }

func (n *Node) sessionUsage(ctx context.Context, p proto.SessionUsageParams) ([]proto.SessionUsage, error) {
	reader := sessionusage.NewReader(n.usage.sessionFile,
		func(id, file string) bool { return n.sessionBlocked(id, headCwd(file)) },
		func(root, file string) bool { return sessionScopeWithin(root, file) && n.scopedTranscriptAllows(file) },
		rolloutThreadID)
	var pass *codexListPass
	if len(p.SessionIDs) > 1 {
		pass = newCodexListPass()
	}
	return sessionusage.Collect(ctx, p, func(id string, s *sessionusage.Session) error {
		// Resolve once. The snapshot and directory policy keep the linked ID.
		transcript, thread := n.runtimes.transcriptOf(id), n.runtimeCodexThreadOf(id)
		target := cmp.Or(transcript, thread, id)
		if !validID(target) || transcript != "" && !namesTranscript(id, transcript) ||
			thread != "" && !namesCodexThread(id, thread) {
			return nil
		}
		path := n.findOwnTranscriptPath(target, pass)
		if (thread == "" || transcript != "") && isClaudeTranscript(path, target) &&
			!n.claudeDirBlocked(sessionusage.ClaudeRoot(path, pass.evalSymlinks)) && n.scopedTranscriptAllows(path) {
			return reader.Claude(ctx, s, path)
		}
		if transcript != "" {
			return nil
		}
		// An unresolved index can only omit a session, never invalidate its snapshot.
		if path == "" && pass != nil && !n.codexBlockedIn(target, pass) {
			if src, ok := n.codexSource(target); ok && (pass.homeUnavailable(src.home) || pass.refreshingRollouts(src.home)) {
				return errors.New("rollout index unavailable")
			}
		}
		return reader.Rollout(ctx, s, path, n.traexHome())
	})
}

type nodeUsage struct {
	reports runtimeUsageReports
	filesMu sync.Mutex // protects the bounded index only, never file IO or parsing
	files   *lru[string, *sessionusage.File]
}

func (c *nodeUsage) sessionFile(path string) *sessionusage.File {
	c.filesMu.Lock()
	defer c.filesMu.Unlock()
	if c.files == nil {
		c.files = newLRU[string, *sessionusage.File](256)
	}
	if entry, ok := c.files.get(path); ok {
		return entry
	}
	entry := new(sessionusage.File)
	c.files.put(path, entry)
	return entry
}
