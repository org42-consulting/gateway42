package omlx

import (
	"context"
	"gateway42/internal/engine"
	"sync"
	"time"
)

// Cache holds each engine's last Overview for a short TTL, so several open
// Engines pages and the dashboard tile cost oMLX at most one round of calls
// per engine per TTL. Concurrent callers for the same engine share one fetch.
type Cache struct {
	ttl      time.Duration
	mu       sync.Mutex
	entries  map[int]Overview
	inflight map[int]chan struct{}
}

func NewCache(ttl time.Duration) *Cache {
	return &Cache{ttl: ttl, entries: map[int]Overview{}, inflight: map[int]chan struct{}{}}
}

// Get returns engine id's Overview: the cached one while fresh, otherwise a
// new Snapshot. The fetch is detached from ctx — one caller giving up never
// cancels it for the others — but Get returns when ctx ends, with the last
// cached Overview or, with none, a "timed out" one.
func (c *Cache) Get(ctx context.Context, id int, name string, a *engine.OpenAICompatAdapter) Overview {
	c.mu.Lock()
	if o, ok := c.entries[id]; ok && time.Since(o.FetchedAt) < c.ttl {
		c.mu.Unlock()
		return o
	}
	done, running := c.inflight[id]
	if !running {
		done = make(chan struct{})
		c.inflight[id] = done
		go func() {
			o := Snapshot(context.Background(), id, name, a)
			c.mu.Lock()
			c.entries[id] = o
			delete(c.inflight, id)
			c.mu.Unlock()
			close(done)
		}()
	}
	c.mu.Unlock()

	select {
	case <-done:
	case <-ctx.Done():
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if o, ok := c.entries[id]; ok {
		return o
	}
	return Overview{EngineID: id, EngineName: name, FetchedAt: time.Now(), State: StateDown,
		Errors: map[string]string{"status": "timed out"}}
}
