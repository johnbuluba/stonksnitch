package ghostfolio

import (
	"sync"
	"time"
)

// cache remembers answers of Ghostfolio's symbol lookup, found or not, for
// a while: the instruments of a history change rarely.
type cache struct {
	ttl time.Duration
	now func() time.Time

	mu      sync.Mutex
	entries map[string]cached
}

type cached struct {
	s     symbol
	found bool
	at    time.Time
}

func newCache(ttl time.Duration) *cache {
	return &cache{ttl: ttl, now: time.Now, entries: map[string]cached{}}
}

// get returns a remembered answer and whether there is one.
func (c *cache) get(key string) (symbol, bool, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok || c.now().Sub(e.at) > c.ttl {
		return symbol{}, false, false
	}
	return e.s, e.found, true
}

func (c *cache) put(key string, s symbol, found bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[key] = cached{s: s, found: found, at: c.now()}
}
