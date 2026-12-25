package agy

import (
	"encoding/json"
	"maps"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agyinput"
	"github.com/nwverse/persona/server/internal/proto"
)

// InputStore holds the per-node cache remembered between two readings of agy panes' background tasks.
// The underlying struct stays unexported behind the alias so the library adds no exported-record count.
type InputStore = inputStore

type inputStore struct {
	mu     sync.Mutex
	logs   map[string]inputLogSeen     // task log path -> how it looked
	convs  map[string]*inputConvSeen   // conversation -> the messages read so far
	starts map[string]inputPaneStarted // pane -> when its agy started
	cards  map[string]inputCardAt      // card id -> the card as first made (CreatedAt and the title stay)
	scans  map[string]agyinput.PaneScan
}

type inputLogSeen struct {
	size        int64
	mod         time.Time
	since, seen time.Time // since: when it first looked like this; seen: the last reading that looked
	// over: the task waits for nothing as long as its log looks like this (it ended, agy answered its prompt, or no
	// command of agy's ran when it was last written): a dead task never writes again, so its card never comes back.
	over bool
}

type inputConvSeen struct {
	read    map[string]bool // message files read (they do not change once written)
	ended   map[string]bool // tasks with an end message
	restart time.Time       // the newest restart notice: no task started before it runs
	seen    time.Time
}

type inputPaneStarted struct {
	start, at time.Time
}

type inputCardAt struct {
	ix   proto.Interaction
	seen time.Time
}

// messages is what conversation's messages directory says of its tasks now: the files not read yet are read once.
func (s *inputStore) messages(conversation, dir string, now time.Time) inputorchConv {
	entries, _ := os.ReadDir(dir)
	s.mu.Lock()
	if s.convs == nil {
		s.convs = map[string]*inputConvSeen{}
	}
	c := s.convs[conversation]
	if c == nil {
		c = &inputConvSeen{read: map[string]bool{}, ended: map[string]bool{}}
		s.convs[conversation] = c
	}
	c.seen = now
	var unread []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") && e.Type().IsRegular() && !c.read[e.Name()] {
			unread = append(unread, e.Name())
		}
	}
	s.mu.Unlock()
	notes := inputorchReadMessages(dir, conversation, unread)
	s.mu.Lock()
	defer s.mu.Unlock()
	for name, m := range notes {
		c.read[name] = true
		if m.Task != "" {
			c.ended[m.Task] = true
		}
		if m.Restart.After(c.restart) {
			c.restart = m.Restart
		}
	}
	return inputorchConv{Ended: maps.Clone(c.ended), Restart: c.restart}
}

// quietFor says whether the log at path has looked as it does (size, modification time) for agyinput.Quiet.
func (s *inputStore) quietFor(path string, info os.FileInfo, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.logs == nil {
		s.logs = map[string]inputLogSeen{}
	}
	l, ok := s.logs[path]
	if !ok || l.size != info.Size() || !l.mod.Equal(info.ModTime()) {
		l = inputLogSeen{size: info.Size(), mod: info.ModTime(), since: now}
	}
	l.seen = now
	s.logs[path] = l
	return now.Sub(l.since) >= agyinput.Quiet
}

// isOver says whether the log at path, looking as info, is of a task known to wait for nothing (markOver).
func (s *inputStore) isOver(path string, info os.FileInfo, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	l, ok := s.logs[path]
	if !ok || !l.over || l.size != info.Size() || !l.mod.Equal(info.ModTime()) {
		return false
	}
	l.seen = now
	s.logs[path] = l
	return true
}

// markOver remembers that the task whose log is at path waits for nothing while its log looks as info.
func (s *inputStore) markOver(path string, info os.FileInfo, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.logs == nil {
		s.logs = map[string]inputLogSeen{}
	}
	l, ok := s.logs[path]
	if !ok || l.size != info.Size() || !l.mod.Equal(info.ModTime()) {
		l = inputLogSeen{size: info.Size(), mod: info.ModTime(), since: now}
	}
	l.over, l.seen = true, now
	s.logs[path] = l
}

func (s *inputStore) scan(pane string, now time.Time) (agyinput.PaneScan, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sc, ok := s.scans[pane]
	return sc, ok && now.Sub(sc.At()) < agyinput.ScanKeep
}

func (s *inputStore) setScan(pane string, sc agyinput.PaneScan) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.scans == nil {
		s.scans = map[string]agyinput.PaneScan{}
	}
	s.scans[pane] = sc
}

// cardTask is the task card id was made for, "" when the card is not known (any more).
func (s *inputStore) cardTask(id string) string {
	s.mu.Lock()
	c, ok := s.cards[id]
	s.mu.Unlock()
	if !ok {
		return ""
	}
	var in proto.CommandInput
	if json.Unmarshal(c.ix.ToolInput, &in) != nil || !agyinput.TaskRe.MatchString(in.Task) {
		return ""
	}
	return in.Task
}

func (s *inputStore) started(pane string, now time.Time) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.starts[pane]
	return st.start, ok && now.Sub(st.at) < agyinput.StartKeep
}

func (s *inputStore) setStarted(pane string, start, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.starts == nil {
		s.starts = map[string]inputPaneStarted{}
	}
	s.starts[pane] = inputPaneStarted{start: start, at: now}
}

func (s *inputStore) card(id string, now time.Time) (proto.Interaction, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.cards[id]
	if ok {
		c.seen = now
		s.cards[id] = c
	}
	return c.ix, ok
}

func (s *inputStore) keepCard(id string, ix proto.Interaction, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cards == nil {
		s.cards = map[string]inputCardAt{}
	}
	s.cards[id] = inputCardAt{ix: ix, seen: now}
}

// prune forgets what no reading looked at for a minute: logs, conversations, panes and cards that went away.
func (s *inputStore) prune(now time.Time) {
	const keep = time.Minute
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, l := range s.logs {
		if now.Sub(l.seen) > keep {
			delete(s.logs, k)
		}
	}
	for k, c := range s.convs {
		if now.Sub(c.seen) > keep {
			delete(s.convs, k)
		}
	}
	for k, st := range s.starts {
		if now.Sub(st.at) > keep {
			delete(s.starts, k)
		}
	}
	for k, sc := range s.scans {
		if now.Sub(sc.At()) > keep {
			delete(s.scans, k)
		}
	}
	for k, c := range s.cards {
		if now.Sub(c.seen) > keep {
			delete(s.cards, k)
		}
	}
}
