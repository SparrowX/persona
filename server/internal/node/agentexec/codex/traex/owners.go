package traex

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/nodeclient"
)

// thread is the subset of the node's paginated Codex thread row the owner scan reads.
type thread struct {
	ID     string
	Source string
	Cwd    string
}

// meta is the subset of a rollout's session metadata the owner scan reads.
type meta struct {
	Root string
	Cwd  string
	Sub  bool
}

// ownerDeps supplies the node-local process, filesystem and rollout lookups the owner scan needs. Every field is
// required except where noted; the node adapter binds the concrete root helpers and keeps mutable vars (such as
// process argv) live through a closure.
type ownerDeps struct {
	Home        string
	Alive       func(pid int) bool
	ProcessArgv func(pid int) ([]string, error)
	// RolloutPath resolves a thread's rollout file under Home ("" when absent).
	RolloutPath func(home, id string) string
	// MetaOf reads the rollout metadata for path.
	MetaOf func(home, path string) Meta
	// Paginated reports whether the home carries the paginated SQLite history.
	Paginated bool
}

// ownerSet groups live writer pids by the conversations they own.
type ownerSet struct {
	Direct        map[int][]string // non-shared per-terminal writer pid -> main thread IDs (newest first)
	Shared        map[int][]string // shared app-server writer pid -> main thread IDs (newest first)
	SharedThreads map[string]bool  // main thread IDs currently locked by a shared app-server writer
	All           map[int][]string // every valid owner file of a pid (newest first), even before its metadata row exists
}

// Conversation reports whether t is a real TRAE conversation rather than a subagent.
func Conversation(t Thread) bool {
	var source map[string]json.RawMessage
	return nodeclient.ValidSessionID(t.ID) && t.Source != "subagent" &&
		!(json.Unmarshal([]byte(t.Source), &source) == nil && source["subagent"] != nil)
}

// ReadOwners maps each live dedicated (non-shared) compatible CLI process to the conversations it writes.
// It mirrors the node's historical owner scan exactly.
func ReadOwners(d OwnerDeps, threads map[string]Thread) OwnerSet {
	set := OwnerSet{
		Direct:        map[int][]string{},
		Shared:        map[int][]string{},
		SharedThreads: map[string]bool{},
		All:           map[int][]string{},
	}
	dir := filepath.Join(d.Home, "thread-writer-locks")
	files, _ := filepath.Glob(filepath.Join(dir, "*.owner.json"))
	type owner struct {
		thread string
		mtime  time.Time
	}
	byPID := map[int][]owner{}
	procName := map[int]string{}
	sharedByName := map[int]bool{}
	for _, f := range files {
		st, err := os.Stat(f)
		if err != nil {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var o struct {
			PID         int    `json:"pid"`
			ProcessName string `json:"process_name"`
		}
		if json.Unmarshal(b, &o) != nil || o.PID <= 0 || !d.Alive(o.PID) {
			continue
		}
		thread := strings.TrimSuffix(filepath.Base(f), ".owner.json")
		if nodeclient.ValidSessionID(thread) {
			byPID[o.PID] = append(byPID[o.PID], owner{thread, st.ModTime()})
			if o.ProcessName != "" {
				if procName[o.PID] == "" {
					procName[o.PID] = o.ProcessName
				}
				if appServerName(o.ProcessName) {
					sharedByName[o.PID] = true
				}
			}
		}
	}
	home := d.Home
	for pid, owners := range byPID {
		sort.Slice(owners, func(i, j int) bool {
			if owners[i].mtime.Equal(owners[j].mtime) {
				return owners[i].thread < owners[j].thread
			}
			return owners[i].mtime.After(owners[j].mtime)
		})
		for _, o := range owners {
			set.All[pid] = append(set.All[pid], o.thread)
		}
		var main, fallback []string
		for _, o := range owners {
			t, known := threads[o.thread]
			if known && Conversation(t) {
				main = append(main, o.thread)
				continue
			}
			p := d.RolloutPath(home, o.thread)
			if p == "" {
				// A new paginated owner can precede its state row. Wait for its source.
				if !known && !d.Paginated {
					fallback = append(fallback, o.thread)
				}
				continue
			}
			m := d.MetaOf(home, p)
			if !known && !m.Sub {
				main = append(main, o.thread)
				continue
			}
			root := m.Root
			if root == o.thread || !nodeclient.ValidSessionID(root) {
				continue
			}
			parent, listed := threads[root]
			if listed && !Conversation(parent) {
				continue
			}
			rootPath := d.RolloutPath(home, root)
			if (listed || rootPath != "") && (rootPath == "" || !d.MetaOf(home, rootPath).Sub) {
				fallback = append(fallback, root)
			}
		}
		ids := main
		if len(ids) == 0 {
			ids = fallback
		}
		if len(ids) == 0 {
			continue
		}
		if sharedByName[pid] || isSharedWriter(d.ProcessArgv, pid, procName[pid]) {
			set.Shared[pid] = ids
			for _, id := range ids {
				set.SharedThreads[id] = true
			}
		} else {
			set.Direct[pid] = ids
		}
	}
	return set
}

// isSharedWriter reports whether pid is a shared app-server writer by name or argv.
func isSharedWriter(processArgv func(int) ([]string, error), pid int, processName string) bool {
	if appServerName(processName) {
		return true
	}
	if processArgv == nil {
		return false
	}
	argv, err := processArgv(pid)
	return err == nil && AppServerArgs(argv)
}
