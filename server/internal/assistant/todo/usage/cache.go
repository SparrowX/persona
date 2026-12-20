package usage

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

type sample struct {
	snapshot proto.SessionUsage
	stale    bool
}

// One in-flight read per session. A batch reserves all misses together under the lock, then does the IO
// without it. Readers that saw an in-flight entry wait only after finishing any work they reserved.
type entry struct {
	done       chan struct{}
	until      time.Time
	sample     sample
	dirty      bool // a failed write still needs saving, even if the counters never change again
	loadFailed bool // only a node response can replace an unread snapshot, including a definitive miss
}

const (
	refreshAfter = time.Minute
	retryAfter   = 15 * time.Second
	cacheSize    = 512
)

func (c *component) snapshots(ctx context.Context, keys map[sessionKey]bool) map[sessionKey]sample {
	if len(keys) == 0 {
		return nil
	}
	online := make(map[wireids.MachineID]bool)
	for _, d := range c.host.DeviceList(ctx) {
		online[wireids.MachineID(d.ID)] = d.Online && d.Reachable && d.SessionUsage
	}

	now := c.now()
	result := make(map[sessionKey]*entry)
	work := make(map[sessionKey]*entry)
	var cold []sessionKey
	c.mu.Lock()
	if c.cache == nil {
		c.cache = make(map[sessionKey]*entry)
	}
	for k := range keys {
		prev := c.cache[k]
		if prev != nil && (prev.until.IsZero() || now.Before(prev.until)) {
			result[k] = prev
			continue
		}
		e := &entry{done: make(chan struct{})}
		if prev == nil || prev.sample.snapshot.SessionID == "" {
			// No answer yet. Retry the durable read after a transient store failure, including while offline.
			cold = append(cold, k)
		} else {
			e.sample.snapshot, e.dirty = prev.sample.snapshot, prev.dirty
		}
		c.cache[k], result[k], work[k] = e, e, e
	}
	c.mu.Unlock()

	if len(work) > 0 {
		c.load(ctx, cold, work)
		c.refresh(ctx, online, work)
		c.save(ctx, work)
		c.mu.Lock()
		for _, e := range work {
			ttl := refreshAfter
			if e.sample.stale || !e.sample.snapshot.Found {
				ttl = retryAfter
			}
			e.until = c.now().Add(ttl)
			close(e.done)
		}
		for k, e := range c.cache {
			if len(c.cache) <= cacheSize {
				break
			}
			if !e.until.IsZero() {
				delete(c.cache, k)
			}
		}
		c.mu.Unlock()
	}
	out := make(map[sessionKey]sample)
	for k, e := range result {
		select {
		case <-ctx.Done():
			return nil
		case <-e.done:
			v := e.sample
			if !online[k.machine] && v.snapshot.Found {
				v.stale = true
			}
			out[k] = v
		}
	}
	return out
}

func (c *component) refresh(ctx context.Context, online map[wireids.MachineID]bool, work map[sessionKey]*entry) {
	byMachine := make(map[wireids.MachineID][]wireids.SessionID)
	for k, e := range work {
		e.sample.stale = e.sample.snapshot.Found
		if online[k.machine] {
			byMachine[k.machine] = append(byMachine[k.machine], k.session)
		}
	}
	if len(byMachine) == 0 {
		return
	}
	var wg sync.WaitGroup
	ctxCall, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	for machine, ids := range byMachine {
		wg.Go(func() {
			slices.Sort(ids)
			for batch := range slices.Chunk(ids, proto.SessionUsageLimit) {
				if ctxCall.Err() != nil {
					return
				}
				var response []proto.SessionUsage
				err := c.host.Call(ctxCall, machine.String(), proto.MethodSessionUsage, proto.SessionUsageParams{SessionIDs: batch}, &response)
				if err != nil {
					continue
				}
				for _, snap := range response {
					if _, ok := slices.BinarySearch(batch, snap.SessionID); !ok {
						continue
					}
					k := sessionKey{machine, snap.SessionID}
					e := work[k]
					if !snap.Found {
						snap = proto.SessionUsage{SessionID: snap.SessionID}
					}
					prev := e.sample.snapshot
					e.sample = sample{snapshot: snap}
					e.dirty = e.dirty || e.loadFailed || snap.Found != prev.Found || snap.Agent != prev.Agent || !slices.Equal(snap.Rows, prev.Rows)
				}
			}
		})
	}
	wg.Wait()
}

// Only the reader that reserved a session can write it. Publish the result even if persistence failed.
func (c *component) save(ctx context.Context, work map[sessionKey]*entry) {
	changed := make(map[string]any)
	for k, e := range work {
		if e.dirty {
			changed[k.setting()] = e.sample.snapshot
		}
	}
	if len(changed) == 0 {
		return
	}
	store := c.host.Store()
	if store == nil {
		return
	}
	if bulk, ok := store.(interface {
		PutSettings(context.Context, map[string]any) error
	}); ok {
		if err := bulk.PutSettings(ctx, changed); err != nil {
			c.host.Logf("saving task usage: %v", err)
			return
		}
	} else {
		for k, v := range changed {
			if err := store.PutSetting(ctx, k, v); err != nil {
				c.host.Logf("saving task usage: %v", err)
				return
			}
		}
	}
	for _, e := range work {
		e.dirty = false
	}
}

// Persist the counters and request digests per session, never the task's links, titles, prompts or paths.
// Independent keys allow simultaneous refreshes and only the visible tasks need loading at restart.
func (k sessionKey) setting() string {
	return fmt.Sprintf("todo_usage.session.v1.%x", sha256.Sum256([]byte(k.machine.String()+"\x00"+k.session.String())))
}

type batchSettingsReader interface {
	Settings(context.Context, []string) (map[string]json.RawMessage, error)
}

func (c *component) load(ctx context.Context, keys []sessionKey, work map[sessionKey]*entry) {
	store := c.host.Store()
	if store == nil || len(keys) == 0 {
		return
	}
	if bulk, ok := store.(batchSettingsReader); ok {
		wanted := make(map[string]sessionKey, len(keys))
		for _, k := range keys {
			wanted[k.setting()] = k
		}
		rows, err := bulk.Settings(ctx, slices.Collect(maps.Keys(wanted)))
		if err != nil {
			for _, k := range keys {
				work[k].loadFailed = true
			}
			c.host.Logf("reading task usage: %v", err)
			return
		}
		for key, data := range rows {
			k, ok := wanted[key]
			var snap proto.SessionUsage
			if ok && json.Unmarshal(data, &snap) == nil && snap.SessionID == k.session {
				work[k].sample.snapshot = snap
			}
		}
		return
	}
	for _, k := range keys {
		var snap proto.SessionUsage
		if ok, err := store.Setting(ctx, k.setting(), &snap); err != nil {
			work[k].loadFailed = true
		} else if ok && snap.SessionID == k.session {
			work[k].sample.snapshot = snap
		}
	}
}
