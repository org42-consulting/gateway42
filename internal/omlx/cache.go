package omlx

import (
	"context"
	"gateway42/internal/engine"
	"sync"
	"time"
)

// staleGrace is how long Get waits for a refresh when it already holds an
// expired overview: long enough for a healthy oMLX to answer, so pages stay
// current, short enough that a hung one costs a page load little.
const staleGrace = 500 * time.Millisecond

// Cache holds each engine's last Overview for a short TTL, so several open
// Engines pages and the dashboard tile cost an engine at most one round of calls
// per engine per TTL. Concurrent callers for the same engine share one fetch.
// When an engine goes down, its overview keeps the last running values,
// marked Stale, so the page shows what was last known rather than zeros.
type Cache struct {
	ttl      time.Duration
	mu       sync.Mutex
	entries  map[int]Overview
	good     map[int]Overview // last overview with State running
	inflight map[int]chan struct{}
	gen      map[int]int  // bumped by Invalidate
	expired  map[int]bool // entry answered a fetch that began before an Invalidate
}

func NewCache(ttl time.Duration) *Cache {
	return &Cache{ttl: ttl, entries: map[int]Overview{}, good: map[int]Overview{}, inflight: map[int]chan struct{}{},
		gen: map[int]int{}, expired: map[int]bool{}}
}

// withLastGood returns a down overview o filled with the sections of the
// last running one, if there is one.
func withLastGood(o, last Overview) Overview {
	if o.State != StateDown || last.State != StateRunning {
		return o
	}
	last.State, last.Stale, last.LastOKAt = StateDown, true, last.FetchedAt
	last.FetchedAt, last.Checks, last.Errors = o.FetchedAt, o.Checks, o.Errors
	return last
}

// Get returns engine id's Overview: the cached one while fresh, otherwise a
// new Snapshot. The fetch is detached from ctx — one caller giving up never
// cancels it for the others. Get returns when ctx ends or, when it already
// holds an expired Overview, after staleGrace; then it answers with the
// cached Overview or, with none, a "timed out" one.
func (c *Cache) Get(ctx context.Context, id int, name string, a *engine.OpenAICompatAdapter) Overview {
	return c.get(ctx, id, name, a, true)
}

// Read is Get without the stale grace: when the cached Overview has expired it
// waits for the new one until ctx ends. The monitor reads through it, so a
// slow engine does not make every reading the previous tick's.
func (c *Cache) Read(ctx context.Context, id int, name string, a *engine.OpenAICompatAdapter) Overview {
	return c.get(ctx, id, name, a, false)
}

func (c *Cache) get(ctx context.Context, id int, name string, a *engine.OpenAICompatAdapter, useGrace bool) Overview {
	c.mu.Lock()
	if o, ok := c.entries[id]; ok && !c.expired[id] && time.Since(o.FetchedAt) < c.ttl {
		c.mu.Unlock()
		return o
	}
	_, haveStale := c.entries[id]
	done, running := c.inflight[id]
	if !running {
		done = make(chan struct{})
		c.inflight[id] = done
		started := c.gen[id]
		go func() {
			snap := CompatSnapshot
			switch engine.KindOf(a.Config().Type).Reader {
			case engine.ReaderOMLX:
				snap = Snapshot
			case engine.ReaderImage:
				snap = ImageSnapshot
			}
			o := snap(context.Background(), id, name, a)
			c.mu.Lock()
			c.expired[id] = c.gen[id] != started
			if o.State == StateRunning {
				c.good[id] = o
			}
			c.entries[id] = withLastGood(o, c.good[id])
			delete(c.inflight, id)
			c.mu.Unlock()
			close(done)
		}()
	}
	c.mu.Unlock()

	var grace <-chan time.Time
	if useGrace && haveStale {
		t := time.NewTimer(staleGrace)
		defer t.Stop()
		grace = t.C
	}
	select {
	case <-done:
	case <-ctx.Done():
	case <-grace:
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if o, ok := c.entries[id]; ok {
		return o
	}
	return Overview{EngineID: id, EngineName: name, FetchedAt: time.Now(), State: StateDown,
		Errors: map[string]string{"status": "timed out"}}
}

// Invalidate drops engine id's cached overview, so the next Get reads oMLX
// again — after a model action, the overview should show its effect at once.
// The last running overview kept for down states stays.
// A fetch already running still answers its callers, but its overview may
// predate the action, so it is not reused.
func (c *Cache) Invalidate(id int) {
	c.mu.Lock()
	delete(c.entries, id)
	c.gen[id]++
	c.mu.Unlock()
}

// Peek returns engine id's last overview, fresh or not, without fetching.
func (c *Cache) Peek(id int) (Overview, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	o, ok := c.entries[id]
	return o, ok
}
