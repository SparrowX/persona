package socketflow

import (
	"slices"
	"sync"
)

// Bootstrap orders hello/replay and initial snapshot batches before the live
// queues start. Its channel is injectable for deterministic writer tests.
type Bootstrap struct {
	mu      sync.Mutex
	frames  [][]byte
	batches chan [][]byte
	sealed  bool
}

// NewBootstrap builds a bootstrap queue. A nil channel gets the production
// capacity of two ordered batches.
func NewBootstrap(batches chan [][]byte) *Bootstrap {
	if batches == nil {
		batches = make(chan [][]byte, 2)
	}
	return &Bootstrap{batches: batches}
}

// Batches is the ordered batch stream consumed by the writer.
func (s *Bootstrap) Batches() <-chan [][]byte { return s.batches }

// Publish appends everything currently in out as the next ordered batch.
func (s *Bootstrap) Publish(out chan []byte, last bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.drain(out)
	s.batches <- s.frames
	s.frames = nil
	if last {
		s.sealed = true
		close(s.batches)
	}
}

// MakeRoom moves queued live frames into the unsealed bootstrap batch.
func (s *Bootstrap) MakeRoom(out chan []byte, frame []byte) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sealed {
		return false
	}
	s.drain(out)
	s.frames = append(s.frames, frame)
	return true
}

func (s *Bootstrap) drain(out chan []byte) {
	n := len(out)
	s.frames = slices.Grow(s.frames, n)
	for range n {
		s.frames = append(s.frames, <-out)
	}
}
