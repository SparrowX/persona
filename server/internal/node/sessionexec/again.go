package sessionexec

import (
	"context"
	"sync"
	"time"
)

// Again tries something again until it is done, one key at a time each, while the connection lasts. The zero Again is ready.
type Again struct {
	mu   sync.Mutex
	keys map[string]*againKey
}

type againKey struct {
	conn  context.Context
	asked bool // since the last try began
	now   bool // the first try is at once
}

// againWaits is how long it waits before each try; the last one stays.
var againWaits = [...]time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second}

// Run has try run again for key, first after a moment, until it says that it is done or conn ends. While it does so on conn
// already, it only makes sure that a try is still to come.
func (a *Again) Run(conn context.Context, key string, try func() (done bool)) {
	a.run(conn, key, false, try)
}

// Now is Run with the first try at once.
func (a *Again) Now(conn context.Context, key string, try func() (done bool)) {
	a.run(conn, key, true, try)
}

func (a *Again) run(conn context.Context, key string, now bool, try func() (done bool)) {
	if conn == nil || conn.Err() != nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if k := a.keys[key]; k != nil && k.conn == conn {
		k.asked = true
		return
	}
	if a.keys == nil {
		a.keys = map[string]*againKey{}
	}
	k := &againKey{conn: conn, now: now}
	a.keys[key] = k
	go a.loop(k, key, try)
}

func (a *Again) loop(k *againKey, key string, try func() bool) {
	for i := 0; ; i++ {
		after := againWaits[min(i, len(againWaits)-1)]
		if k.now {
			after = 0
			if i > 0 {
				after = againWaits[min(i-1, len(againWaits)-1)]
			}
		}
		wait := time.NewTimer(after)
		select {
		case <-wait.C:
		case <-k.conn.Done():
			wait.Stop()
			a.end(k, key, true)
			return
		}
		a.mu.Lock()
		k.asked = false
		a.mu.Unlock()
		if try() && a.end(k, key, false) {
			return
		}
	}
}

// end forgets k, unless another try was asked for meanwhile.
func (a *Again) end(k *againKey, key string, anyway bool) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if k.asked && !anyway {
		return false
	}
	if a.keys[key] == k {
		delete(a.keys, key)
	}
	return true
}
