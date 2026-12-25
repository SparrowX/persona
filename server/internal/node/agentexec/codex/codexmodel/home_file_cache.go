package codexmodel

import (
	"os"
	"path/filepath"
	"sync"
	"time"
)

// homeFileEntry is one home's models_cache.json snapshot keyed by its mtime and
// size, so a changed file is re-read while an unchanged one is reused.
type homeFileEntry[E any] struct {
	mod    time.Time
	size   int64
	models map[string]E
}

// HomeFileCache caches a per-home JSON file's parsed model map. The node owns
// the model value type and its reader; the package owns file stat and locking.
// The file read runs under the cache lock, serializing reads of one home.
type HomeFileCache[E any] struct {
	mu     sync.Mutex
	byHome map[string]homeFileEntry[E]
}

// NewHomeFileCache builds an empty cache.
func NewHomeFileCache[E any]() *HomeFileCache[E] {
	return &HomeFileCache[E]{byHome: map[string]homeFileEntry[E]{}}
}

// Lookup returns model for home from the cache of file (normally
// <home>/models_cache.json). load parses the file and is called only when the
// cached mtime/size differ or the home was not cached. A missing file, an
// empty home/model, or an absent model yields the zero value and listed=false.
func (c *HomeFileCache[E]) Lookup(file, home, model string, load func(home string) map[string]E) (E, bool) {
	var zero E
	if home == "" || model == "" {
		return zero, false
	}
	st, err := os.Stat(file)
	if err != nil {
		return zero, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	cached, ok := c.byHome[home]
	if !ok || !cached.mod.Equal(st.ModTime()) || cached.size != st.Size() {
		models := load(home)
		cached = homeFileEntry[E]{mod: st.ModTime(), size: st.Size(), models: models}
		c.byHome[home] = cached
	}
	e, listed := cached.models[model]
	return e, listed
}

// ModelsCachePath joins a home with its models_cache.json file.
func ModelsCachePath(home string) string {
	return filepath.Join(home, "models_cache.json")
}
