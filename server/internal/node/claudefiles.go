package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
)

// The session list is rebuilt every second (pollAgents) and reads every running claude's sessions/<pid>.json each
// time (liveClaudes): claudeFiles keeps each file as last parsed until its identity, size, or modification time
// changes. The racy-window, bounded read, handle-stat and directory-listing cache cores live in
// node/agentexec/claude/c1file_cache.go.
const claudeFileMaxBytes = claude.FileMaxBytes

// claudeFiles is the parsed sessions/<pid>.json by path, plus the directory listing cache. The zero value is ready to
// use.
type claudeFiles struct {
	mu    sync.Mutex
	files map[string]claudeFile
	dirs  claude.DirListingCache
}

type claudeFile struct {
	info os.FileInfo
	proc claudeProc
	ok   bool // the file decoded
}

// parse is path's claudeProc (without pid and dir), read again only when st says the file changed since it was kept;
// ok is false when the file did not read or decode.
func (c *claudeFiles) parse(path string, st os.FileInfo) (claudeProc, bool) {
	c.mu.Lock()
	e, hit := c.files[path]
	c.mu.Unlock()
	if hit && claude.SameFileIdentity(e.info, st) {
		return e.proc, e.ok
	}
	b, info, cacheable, readOK := claude.ReadSessionFileBytes(path, st)
	if !readOK {
		return claudeProc{}, false
	}
	var p claudeProc
	ok := json.Unmarshal(b, &p) == nil
	c.mu.Lock()
	if cacheable {
		if c.files == nil {
			c.files = map[string]claudeFile{}
		}
		c.files[path] = claudeFile{info: info, proc: p, ok: ok}
	} else {
		delete(c.files, path)
	}
	c.mu.Unlock()
	return p, ok
}

// jsonNames is the *.json names in dir, sorted, cached by directory mtime via claude.DirListingCache.
func (c *claudeFiles) jsonNames(dir string) []string {
	return c.dirs.JSONNames(dir)
}

// jsonNamesSettled is jsonNames together with whether dir's listing is settled past claude.FileRacyWindow.
func (c *claudeFiles) jsonNamesSettled(dir string) ([]string, bool) {
	return c.dirs.JSONNamesSettled(dir)
}

// keep drops the kept files in dirs that were not listed this pass (their claude removed them on exit, or no process
// has their pid), so the map holds only files that exist and may be live. Files in other directories (another
// caller's scope) are left alone.
func (c *claudeFiles) keep(dirs []string, listed map[string]bool) {
	clean := claude.CleanPathSet(dirs)
	c.mu.Lock()
	defer c.mu.Unlock()
	for path := range c.files {
		if !listed[path] && clean[filepath.Dir(path)] {
			delete(c.files, path)
		}
	}
}
