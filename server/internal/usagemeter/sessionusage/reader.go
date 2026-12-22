package sessionusage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexmodel"
	"github.com/nwverse/persona/server/internal/node/codexrewrite"
	"github.com/nwverse/persona/server/internal/tokenuse"
	"github.com/nwverse/persona/server/internal/tokenuse/usageparse"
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
func (r *Reader) readable(ctx context.Context, s *Session, path string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return false, err
	}
	return info.Mode().IsRegular() && !r.blocked(s.snapshot.SessionID.String(), path), nil
}

func (r *Reader) read(ctx context.Context, s *Session, path, sub, agent string) (bool, error) {
	if ok, err := r.readable(ctx, s, path); err != nil || !ok {
		return false, err
	}
	parser := usageparse.ClaudeParser
	if agent != tokenuse.Claude {
		parser = func() tokenuse.Parser { return usageparse.CodexParser(agent) }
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
func (r *Reader) Rollout(ctx context.Context, s *Session, path, traexHome string) error {
	if !strings.HasPrefix(filepath.Base(path), "rollout-") || codexrewrite.RolloutID(path) == "" {
		return nil
	}
	home := codexmodel.HomeOf(path)
	if dir := filepath.Dir(path); filepath.Base(dir) == "archived_sessions" {
		home = filepath.Dir(dir)
	}
	if home == "" || !r.allowed(home, path) {
		return nil
	}
	agent := tokenuse.Codex
	if home == traexHome {
		agent = tokenuse.Traex
	}
	// An incomplete continuation header is a read failure unless the file
	// would be excluded anyway. Only a known ID can prove a different thread.
	threadOf := func(file string) (string, error) {
		if id := r.threadID(home, file); id != "" {
			return id, nil
		}
		if ok, err := r.readable(ctx, s, file); err != nil || !ok {
			return "", err
		}
		return "", errors.New("unknown rollout thread")
	}
	thread, err := threadOf(path)
	if err != nil || thread == "" {
		return err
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
		if file == path || !r.allowed(home, file) {
			continue
		}
		id, err := threadOf(file)
		if err != nil {
			return err
		}
		if id != thread {
			continue
		}
		if _, err := r.read(ctx, s, file, "", agent); err != nil {
			return err
		}
	}
	return nil
}

// AgentFileID says whether id can name a subagent's file (agent-<id>.jsonl) in its directory.
func AgentFileID(id string) bool { return id != "" && !strings.ContainsAny(id, "/.\\") }

// SubagentsDirOf is the directory of the subagents of the Claude Code transcript at path: <session>/subagents for a
// session's, the one it is in for a subagent's own (its nested ones are beside it). "" for a Codex rollout.
func SubagentsDirOf(path string) string {
	if !strings.HasSuffix(path, ".jsonl") || strings.HasPrefix(filepath.Base(path), "rollout-") {
		return ""
	}
	if dir := filepath.Dir(path); filepath.Base(dir) == "subagents" {
		return dir
	}
	return filepath.Join(strings.TrimSuffix(path, ".jsonl"), "subagents")
}

// ClaudeRoot returns both spellings of the config root of <root>/projects/<project>/<id>.jsonl.
// A cached main path must pass the current policy before opening its header or listing its subagents.
func ClaudeRoot(path string, resolve func(string) (string, error)) (string, string) {
	root := filepath.Dir(filepath.Dir(filepath.Dir(path)))
	real, _ := resolve(root)
	return root, real
}

// Claude keeps workflow subagent IDs distinct from ordinary subagent IDs.
func (r *Reader) Claude(ctx context.Context, s *Session, path string) error {
	if ok, err := r.read(ctx, s, path, "", tokenuse.Claude); err != nil || !ok {
		return err
	}
	dir := SubagentsDirOf(path)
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
