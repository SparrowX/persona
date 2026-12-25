package assistant

import (
	"maps"
	"sync"
	"time"
)

// PromptCaching1hEnv makes Claude Code mark its cache breakpoints
// {"type":"ephemeral","ttl":"1h"}.
const PromptCaching1hEnv = "ENABLE_PROMPT_CACHING_1H"

// CacheWarmCooldown is how long a tripped (launcher, upstream, settings stamp)
// cache-warm circuit stays bypassed before allowing a fresh mount attempt.
const CacheWarmCooldown = 30 * time.Minute

// ProxyEnvKeys returns the canonical proxy environment variable spellings
// inspected when resolving effective proxy routing for assistant starts.
func ProxyEnvKeys() []string {
	return []string{
		"HTTP_PROXY", "http_proxy",
		"HTTPS_PROXY", "https_proxy",
		"ALL_PROXY", "all_proxy",
		"NO_PROXY", "no_proxy",
	}
}

// CacheWarmBreaker tracks per-(route, settings stamp) cooldowns for cache-warm
// reverse proxies and the global cache-keepalive enable switch. The zero value
// is ready for use and safe for concurrent callers.
type CacheWarmBreaker struct {
	mu       sync.Mutex
	breakers map[WarmRoute]map[string]time.Time
	disabled bool
	nowFn    func() time.Time
}

// SetNow overrides the clock used for cooldown comparisons; nil restores time.Now.
func (b *CacheWarmBreaker) SetNow(fn func() time.Time) {
	b.mu.Lock()
	b.nowFn = fn
	b.mu.Unlock()
}

// Now returns the breaker's current clock reading.
func (b *CacheWarmBreaker) Now() time.Time {
	b.mu.Lock()
	fn := b.nowFn
	b.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return time.Now()
}

func (b *CacheWarmBreaker) nowLocked() time.Time {
	if b.nowFn != nil {
		return b.nowFn()
	}
	return time.Now()
}

// Disabled reports whether cache warming is currently disabled.
func (b *CacheWarmBreaker) Disabled() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.disabled
}

// SetEnabled updates the global cache-warm enable switch. When transitioning
// from enabled to disabled it clears all active cooldowns and returns true so
// the owning pool can forget live proxy snapshots.
func (b *CacheWarmBreaker) SetEnabled(enabled bool) (becameDisabled bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.disabled == !enabled {
		return false
	}
	b.disabled = !enabled
	if !enabled {
		clear(b.breakers)
		return true
	}
	return false
}

// Clear drops every active cooldown without changing the enabled state.
func (b *CacheWarmBreaker) Clear() {
	b.mu.Lock()
	clear(b.breakers)
	b.mu.Unlock()
}

// Prune removes cooldown entries that have expired at or before now.
func (b *CacheWarmBreaker) Prune(now time.Time) {
	b.mu.Lock()
	b.pruneLocked(now)
	b.mu.Unlock()
}

func (b *CacheWarmBreaker) pruneLocked(now time.Time) {
	for route, stamps := range b.breakers {
		maps.DeleteFunc(stamps, func(_ string, until time.Time) bool { return !now.Before(until) })
		if len(stamps) == 0 {
			delete(b.breakers, route)
		}
	}
}

// Bypassed reports whether (route, stamp) is currently in an active cooldown.
func (b *CacheWarmBreaker) Bypassed(route WarmRoute, stamp string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pruneLocked(b.nowLocked())
	_, bypass := b.breakers[route][stamp]
	return bypass
}

// Trip records a cooldown for (route, stamp) if cache warming is enabled and
// no active cooldown already covers it. It returns true only when a new
// cooldown window is opened.
func (b *CacheWarmBreaker) Trip(route WarmRoute, stamp string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.disabled {
		return false
	}
	now := b.nowLocked()
	stamps := b.breakers[route]
	if now.Before(stamps[stamp]) {
		return false
	}
	if b.breakers == nil {
		b.breakers = make(map[WarmRoute]map[string]time.Time)
	}
	if stamps == nil {
		stamps = make(map[string]time.Time)
		b.breakers[route] = stamps
	}
	stamps[stamp] = now.Add(CacheWarmCooldown)
	return true
}
