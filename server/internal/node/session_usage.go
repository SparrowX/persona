package node

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/tokenuse"
	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/wireids"
)

func init() { nodeRPC(proto.MethodSessionUsage, (*Node).sessionUsage) }

// sessionUsage keeps each session independent. Two tasks in a batch can legitimately refer to the same
// history. Only the manager knows which records to count together.
func (n *Node) sessionUsage(ctx context.Context, p proto.SessionUsageParams) ([]proto.SessionUsage, error) {
	if len(p.SessionIDs) > proto.SessionUsageLimit {
		return nil, errors.New("too many sessions")
	}
	out := make([]proto.SessionUsage, 0, len(p.SessionIDs))
	seen := make(map[wireids.SessionID]bool)
	segments := make(map[string]map[string][]string)
	var pass *codexListPass
	if len(p.SessionIDs) > 1 {
		pass = newCodexListPass()
	}
	for _, id := range p.SessionIDs {
		if seen[id] {
			continue
		}
		seen[id] = true
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		session := proto.SessionUsage{SessionID: id}
		if validID(id.String()) && n.collectSessionUsage(ctx, &session, pass, segments) != nil {
			// An omitted answer retains the last known snapshot as stale. A definitive miss clears it.
			continue
		}
		out = append(out, session)
	}
	return out, ctx.Err()
}

func (n *Node) collectSessionUsage(ctx context.Context, s *proto.SessionUsage, pass *codexListPass, segments map[string]map[string][]string) error {
	id := s.SessionID.String()
	path := n.transcriptPathIn(id, pass)
	if path == "" {
		return nil
	}
	byID := make(map[string]int)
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
		rows, err := n.sessionFiles.read(ctx, file, ad)
		if err != nil {
			return false, err
		}
		s.Agent = ad.agent()
		for _, r := range rows {
			if r.ID != "" {
				if i, ok := byID[r.ID]; ok {
					s.Rows[i].MergeCopy(r)
					continue
				}
				byID[r.ID] = len(s.Rows)
			}
			r.Subagent = sub
			s.Rows = append(s.Rows, r)
		}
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
		s.Found = true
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
	s.Found = true
	return nil
}

// Each entry has its own lock. The bounded index is never locked during file IO or parsing.
type sessionUsageFiles struct {
	mu    sync.Mutex
	files *lru[string, *sessionUsageFile]
}

type sessionUsageFile struct {
	mu       sync.Mutex
	info     os.FileInfo
	boundary [sha256.Size]byte
	off      int64
	parser   tokenuse.Parser
	rows     []proto.SessionUsageRow
}

func (c *sessionUsageFiles) read(ctx context.Context, path string, ad usageAdapter) ([]proto.SessionUsageRow, error) {
	c.mu.Lock()
	if c.files == nil {
		c.files = newLRU[string, *sessionUsageFile](256)
	}
	entry, ok := c.files.get(path)
	if !ok {
		entry = &sessionUsageFile{}
		c.files.put(path, entry)
	}
	c.mu.Unlock()
	entry.mu.Lock()
	defer entry.mu.Unlock()
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() {
		return nil, os.ErrInvalid
	}
	if entry.info != nil && os.SameFile(st, entry.info) && st.Size() == entry.info.Size() && st.ModTime().Equal(entry.info.ModTime()) {
		return slices.Clone(entry.rows), nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(st, opened) {
		return nil, os.ErrInvalid
	}
	st = opened
	compressed := strings.HasSuffix(path, ".zst")
	resume := entry.info != nil && !compressed && os.SameFile(st, entry.info) && st.Size() > entry.info.Size()
	if resume {
		boundary, err := usageBoundary(f, entry.off)
		if err != nil {
			return nil, err
		}
		resume = boundary == entry.boundary
	}
	if !resume {
		entry.parser, entry.rows, entry.off = ad.parser(), nil, 0
	}
	var reader io.Reader = io.NewSectionReader(f, entry.off, st.Size()-entry.off)
	if compressed {
		var closeReader func()
		reader, closeReader, err = codexRolloutReader(f)
		if err != nil {
			return nil, err
		}
		defer closeReader()
	}
	consumed, err := scanLines(reader, func(line []byte, _, _ int64) bool {
		if ctx.Err() != nil {
			return false
		}
		entry.line(line)
		return true
	})
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		entry.info = nil
		return nil, err
	}
	entry.off += consumed
	if !compressed {
		entry.boundary, err = usageBoundary(f, entry.off)
		if err != nil {
			entry.info = nil
			return nil, err
		}
	}
	entry.info = st
	return slices.Clone(entry.rows), nil
}

// Check the head and the last complete record's tail before resuming. A same-inode rewrite can keep the
// session header and grow past the old offset. A partially written record can change freely after that offset.
func usageBoundary(f io.ReaderAt, end int64) ([sha256.Size]byte, error) {
	var sample [512]byte
	head := min(end, 256)
	tail := min(end-head, 256)
	if _, err := f.ReadAt(sample[:head], 0); err != nil {
		return [sha256.Size]byte{}, err
	}
	if tail > 0 {
		if _, err := f.ReadAt(sample[head:head+tail], end-tail); err != nil {
			return [sha256.Size]byte{}, err
		}
	}
	return sha256.Sum256(sample[:head+tail]), nil
}

func (f *sessionUsageFile) line(line []byte) {
	r, ok := f.parser.Line(line)
	if !ok {
		return
	}
	if r.More {
		prev := &f.rows[len(f.rows)-1]
		prev.Input += r.Input
		prev.Output += r.Output
		prev.CacheRead += r.CacheRead
		prev.CacheWrite += r.CacheWrite
		prev.CacheWrite1h += r.CacheWrite1h
		prev.Fast = prev.Fast || r.Fast
		return
	}
	row := proto.SessionUsageRow{TokenUsage: transcript.ItemUsage(r.Model, r.Fast, r.Tokens)}
	if r.Key != "" {
		digest := sha256.Sum256([]byte(r.Key))
		row.ID = base64.RawURLEncoding.EncodeToString(digest[:16])
	}
	if !r.Time.IsZero() {
		row.Day = r.Time.UTC().Format("2006-01-02")
	}
	f.rows = append(f.rows, row)
}
