package resident

import (
	"encoding/json"
	"os"
	"sync"
	"time"
)

// occurrenceMax bounds the times one store keeps; the oldest go first.
const occurrenceMax = 1024

// occurrenceStore is the tiny durable map of a request's key -> when it was
// first made, so that the same request made again to a process that started
// after this one keeps its time: a plugin permission after a hot-upgrade exec
// (PermLedger), a runtime's card after any restart (CardTimes). It is a
// best-effort hint: a missing, unreadable or corrupt file yields an empty map
// and the caller mints a fresh time, never an allow. The file sits under the
// node's excluded run/ coordination tree, is private, and is rebuildable state
// rather than backup data.
type occurrenceStore struct {
	path string        // "": in memory only
	keep time.Duration // how long a time stays that nothing forgets
	now  func() time.Time
	mu   sync.Mutex
	mem  map[string]time.Time
}

func newOccurrenceStore(path string, keep time.Duration, now func() time.Time) *occurrenceStore {
	s := &occurrenceStore{path: path, keep: keep, now: now, mem: map[string]time.Time{}}
	s.load() // best effort; the constructor runs outside ledger locks
	return s
}

// load reads the hint file once. Any failure leaves the empty map.
func (s *occurrenceStore) load() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.path == "" {
		return
	}
	b, err := os.ReadFile(s.path)
	if err != nil || len(b) == 0 {
		return
	}
	var raw map[string]time.Time
	if err := json.Unmarshal(b, &raw); err != nil {
		return
	}
	for key, at := range raw {
		if !at.IsZero() {
			s.mem[key] = at
		}
	}
	s.compactLocked()
}

// recall returns the kept first time for key.
func (s *occurrenceStore) recall(key string) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.mem[key]
	return at, ok && s.now().Sub(at) < s.keep
}

// remember upserts key and atomically persists the map. An unchanged value is
// not rewritten. Persistence errors are ignored: losing the hint only degrades
// to a fresh timestamp and never grants a decision.
func (s *occurrenceStore) remember(key string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cur, ok := s.mem[key]; ok && cur.Equal(at) {
		return
	}
	s.mem[key] = at
	s.compactLocked()
	s.flushLocked()
}

// forget drops key, from the file too: the next request under it is another
// one.
func (s *occurrenceStore) forget(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.mem[key]; !ok {
		return
	}
	delete(s.mem, key)
	s.compactLocked()
	s.flushLocked()
}

// compactLocked drops the times older than keep, and the oldest beyond
// occurrenceMax.
func (s *occurrenceStore) compactLocked() {
	cutoff := s.now().Add(-s.keep)
	for key, at := range s.mem {
		if !at.After(cutoff) {
			delete(s.mem, key)
		}
	}
	for len(s.mem) > occurrenceMax {
		oldest, first := "", time.Time{}
		for key, at := range s.mem {
			if first.IsZero() || at.Before(first) {
				oldest, first = key, at
			}
		}
		delete(s.mem, oldest)
	}
}

// flushLocked atomically replaces the hint file. Caller holds s.mu.
func (s *occurrenceStore) flushLocked() {
	if s.path == "" {
		return
	}
	b, err := json.Marshal(s.mem)
	if err != nil {
		return
	}
	_ = WritePrivateFile(s.path, b)
}
