package nodekit

import "sync"

// strayStart is a visitor's start that its runtime answered as another session: something runs that is not the session
// asked for. It is the visitor's, in process kept, until that process ends, the session it answered with is listed as the
// visitor's (theirs), or it was stopped.
type strayStart struct {
	kept, answer string
	theirs       bool // the answer is a new session, noted as the visitor's; else it may be someone's
}

// Astray records that session's start (Start) was answered as answer: a new session that is noted as the visitor's
// (theirs), or one that may be someone else's ("": that is).
func (s *SessionProcesses) Astray(session, answer string, theirs bool) {
	kept := s.at[session].kept
	if kept == "" {
		return
	}
	if s.stray == nil {
		s.stray = map[string]strayStart{}
	}
	s.stray[session] = strayStart{kept, answer, theirs}
}

// Stopped records that what Astray told of session was stopped: it counts no longer than one that is not listed yet.
func (s *SessionProcesses) Stopped(session string) { delete(s.stray, session) }

// StrayOf is the session that was asked for when its start was answered as session, which was not noted as the visitor's
// ("" none).
func (s *SessionProcesses) StrayOf(session string) string {
	for asked, stray := range s.stray {
		if stray.answer == session && !stray.theirs {
			return asked
		}
	}
	return ""
}

// StartsUnderWay are the starts runtimes have been asked for and have not answered: what they start may be there already.
type StartsUnderWay struct {
	mu     sync.Mutex
	starts map[startUnderWay]int
}

type startUnderWay struct{ runtime, session string }

// Begin notes a start of session ("": the runtime names it) that runtime is asked for, until the func is called.
func (u *StartsUnderWay) Begin(runtime, session string) (answered func()) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.starts == nil {
		u.starts = map[startUnderWay]int{}
	}
	start := startUnderWay{runtime, session}
	u.starts[start]++
	return func() {
		u.mu.Lock()
		defer u.mu.Unlock()
		if u.starts[start]--; u.starts[start] == 0 {
			delete(u.starts, start)
		}
	}
}

// MayBe says whether session, which runtime answered another start with, may be of a start that is under way.
func (u *StartsUnderWay) MayBe(runtime, session string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	for start := range u.starts {
		if start.session == session || start == (startUnderWay{runtime, ""}) {
			return true
		}
	}
	return false
}
