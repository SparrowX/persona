package directionwake

import (
	"strings"
	"sync"
	"time"
	"unicode"
)

// SayEvery is how often the same failure of one decision's push is logged while the sweep tries it every minute.
const SayEvery = time.Hour

// Said remembers which failures were logged and when, so that one that repeats is logged once in SayEvery. The zero Said
// has logged nothing.
type Said struct {
	mu sync.Mutex
	at map[string]time.Time
}

// Due says err about id is to be logged at now, and counts it as logged. The numbers in err do not make it another one
// (a duration, a request id).
func (s *Said) Due(id string, err error, now time.Time) bool {
	key := id + "\x00" + strings.Map(func(r rune) rune {
		if unicode.IsDigit(r) {
			return -1
		}
		return r
	}, err.Error())
	s.mu.Lock()
	defer s.mu.Unlock()
	if at, ok := s.at[key]; ok && now.Sub(at) < SayEvery {
		return false
	}
	if s.at == nil {
		s.at = map[string]time.Time{}
	}
	for k, at := range s.at {
		if now.Sub(at) >= SayEvery {
			delete(s.at, k)
		}
	}
	s.at[key] = now
	return true
}
