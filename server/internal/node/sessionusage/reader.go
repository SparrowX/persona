package sessionusage

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/node/codexrewrite"
	"github.com/nwverse/persona/server/internal/tokenuse"
	usagemeterlocal "github.com/nwverse/persona/server/internal/usagemeter/local"
)

// Reader shares a rollout index across a batch, but checks the node's current
// scope and blocked directories on every file, even on a cache hit.
type Reader struct {
	entry    func(string) *File
	blocked  func(id, path string) bool
	allowed  func(root, path string) bool
	threadID func(home, path string) string
	segments map[string]map[string][]string
}

// NewReader borrows the node's file cache and path policies for one batch.
func NewReader(entry func(string) *File, blocked func(id, path string) bool, allowed func(root, path string) bool, threadID func(home, path string) string) *Reader {
	return &Reader{entry: entry, blocked: blocked, allowed: allowed, threadID: threadID, segments: make(map[string]map[string][]string)}
}

// An excluded file (false, nil) is a miss only for the primary transcript.
// A read error omits the whole answer so the manager keeps its previous snapshot.
func (r *Reader) read(ctx context.Context, s *Session, path, sub, agent string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || r.blocked(s.snapshot.SessionID.String(), path) {
		return false, nil
	}
	parser := tokenuse.ClaudeParser
	if agent != tokenuse.Claude {
		parser = func() tokenuse.Parser { return tokenuse.CodexParser(agent) }
	}
	rows, err := r.entry(path).Read(ctx, path, parser)
	if err != nil {
		return false, err
	}
	s.Add(agent, sub, rows)
	return true, nil
}

// Rollout reads the newest segment first. Only earlier segments with a matching
// thread header contribute, including archived and compressed files.
func (r *Reader) Rollout(ctx context.Context, s *Session, home, path, agent string) error {
	thread := r.threadID(home, path)
	if thread == "" {
		return nil
	}
	if ok, err := r.read(ctx, s, path, "", agent); err != nil || !ok {
		return err
	}
	if r.segments[home] == nil {
		r.segments[home] = make(map[string][]string)
		for _, file := range usagemeterlocal.AllRolloutPaths(home) {
			key := codexrewrite.RolloutID(file)
			r.segments[home][key] = append(r.segments[home][key], file)
		}
	}
	for _, file := range r.segments[home][codexrewrite.RolloutID(path)] {
		if file == path || !r.allowed(home, file) || r.threadID(home, file) != thread {
			continue
		}
		if _, err := r.read(ctx, s, file, "", agent); err != nil {
			return err
		}
	}
	return nil
}

// Claude keeps workflow subagent IDs distinct from ordinary subagent IDs.
func (r *Reader) Claude(ctx context.Context, s *Session, path, dir string) error {
	if ok, err := r.read(ctx, s, path, "", tokenuse.Claude); err != nil || !ok {
		return err
	}
	for _, pattern := range []string{filepath.Join(dir, "agent-*.jsonl"), filepath.Join(dir, "workflows", "*", "agent-*.jsonl")} {
		files, _ := filepath.Glob(pattern)
		for _, file := range files {
			if !r.allowed(filepath.Dir(path), file) {
				continue
			}
			sub := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(file), "agent-"), ".jsonl")
			if parent := filepath.Dir(file); parent != dir {
				sub = filepath.Base(parent) + "/" + sub
			}
			if _, err := r.read(ctx, s, file, sub, tokenuse.Claude); err != nil {
				return err
			}
		}
	}
	return nil
}
