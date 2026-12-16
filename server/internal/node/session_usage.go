package node

import (
	"context"
	"path/filepath"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/node/sessionusage"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/tokenuse"
)

func init() { nodeRPC(proto.MethodSessionUsage, (*Node).sessionUsage) }

func (n *Node) sessionUsage(ctx context.Context, p proto.SessionUsageParams) ([]proto.SessionUsage, error) {
	reader := sessionusage.NewReader(n.sessionFiles.entry,
		func(id, file string) bool { return n.sessionBlocked(id, headCwd(file)) },
		func(root, file string) bool { return sessionScopeWithin(root, file) && n.scopedTranscriptAllows(file) },
		rolloutThreadID)
	var pass *codexListPass
	if len(p.SessionIDs) > 1 {
		pass = newCodexListPass()
	}
	return sessionusage.Collect(ctx, p, func(id string, s *sessionusage.Session) error {
		if !validID(id) {
			return nil
		}
		path := n.transcriptPathIn(id, pass)
		if path == "" {
			return nil
		}
		if strings.HasPrefix(filepath.Base(path), "rollout-") && rolloutID(path) != "" {
			home := codexHomeOf(path)
			if dir := filepath.Dir(path); filepath.Base(dir) == "archived_sessions" {
				home = filepath.Dir(dir)
			}
			if home == "" || !sessionScopeWithin(home, path) {
				return nil
			}
			agent := tokenuse.Codex
			if home == n.traexHome() {
				agent = tokenuse.Traex
			}
			return reader.Rollout(ctx, s, home, path, agent)
		}
		if !isClaudeTranscript(path, id) {
			return nil
		}
		return reader.Claude(ctx, s, path, subagentsDirOf(path))
	})
}

// Each entry has its own lock. The bounded index is never locked during file IO or parsing.
type sessionUsageFiles struct {
	mu    sync.Mutex
	files *lru[string, *sessionusage.File]
}

func (c *sessionUsageFiles) entry(path string) *sessionusage.File {
	c.mu.Lock()
	defer c.mu.Unlock()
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
