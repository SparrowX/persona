package node

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/node/sessionusage"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/tokenuse"
)

func init() { nodeRPC(proto.MethodSessionUsage, (*Node).sessionUsage) }

func (n *Node) sessionUsage(ctx context.Context, p proto.SessionUsageParams) ([]proto.SessionUsage, error) {
	segments := make(map[string]map[string][]string)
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
		// An excluded file (false, nil) is a miss only for the primary transcript.
		// Any read error omits the whole answer so the manager keeps its previous snapshot.
		read := func(file, sub string, ad usageAdapter) (bool, error) {
			if err := ctx.Err(); err != nil {
				return false, err
			}
			info, err := os.Lstat(file)
			if err != nil {
				return false, err
			}
			if !info.Mode().IsRegular() || n.sessionBlocked(id, headCwd(file)) {
				return false, nil
			}
			rows, err := n.sessionFiles.entry(file).Read(ctx, file, ad.parser)
			if err != nil {
				return false, err
			}
			s.Add(ad.agent(), sub, rows)
			return true, nil
		}
		if strings.HasPrefix(filepath.Base(path), "rollout-") && rolloutID(path) != "" {
			home := codexHomeOf(path)
			if dir := filepath.Dir(path); filepath.Base(dir) == "archived_sessions" {
				home = filepath.Dir(dir)
			}
			if home == "" || !sessionScopeWithin(home, path) {
				return nil
			}
			ad := codexUsage{name: tokenuse.Codex}
			if home == n.traexHome() {
				ad.name = tokenuse.Traex
			}
			thread := rolloutThreadID(home, path)
			if thread == "" {
				return nil
			}
			if ok, err := read(path, "", ad); err != nil || !ok {
				return err
			}
			// The transcript lookup gives only the newest segment. Index filenames once per home and batch,
			// then check the headers of this thread's candidates (including archived and compressed files).
			if segments[home] == nil {
				segments[home] = make(map[string][]string)
				for _, p := range allRolloutPaths(home) {
					key := rolloutID(p)
					segments[home][key] = append(segments[home][key], p)
				}
			}
			for _, p := range segments[home][rolloutID(path)] {
				if p == path || !sessionScopeWithin(home, p) || !n.scopedTranscriptAllows(p) || rolloutThreadID(home, p) != thread {
					continue
				}
				if _, err := read(p, "", ad); err != nil {
					return err
				}
			}
			return nil
		}
		if !isClaudeTranscript(path, id) {
			return nil
		}
		if ok, err := read(path, "", claudeUsage{}); err != nil || !ok {
			return err
		}
		dir := subagentsDirOf(path)
		for _, pattern := range []string{filepath.Join(dir, "agent-*.jsonl"), filepath.Join(dir, "workflows", "*", "agent-*.jsonl")} {
			files, _ := filepath.Glob(pattern)
			for _, file := range files {
				if !sessionScopeWithin(filepath.Dir(path), file) || !n.scopedTranscriptAllows(file) {
					continue
				}
				sub := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(file), "agent-"), ".jsonl")
				if parent := filepath.Dir(file); parent != dir {
					sub = filepath.Base(parent) + "/" + sub
				}
				if _, err := read(file, sub, claudeUsage{}); err != nil {
					return err
				}
			}
		}
		return nil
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
