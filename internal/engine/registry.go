// Package engine is Gateway42's view of its upstream model engines: the
// engine configuration and its adapters, the HTTP clients and stream
// deadlines that talk to them, the probe cache that knows which engines are
// up and what models they hold, and model-aware routing built on it.
//
// A Registry holds all of that state. main creates one; the API server routes
// completions with it and the admin console edits engines through it.
package engine

import (
	"sync"
	"sync/atomic"
	"time"
)

// Settings is where the engine list is persisted: one JSON value under the
// "engines" key. *store.Store satisfies it.
type Settings interface {
	Setting(key string) (string, bool, error)
	SetSetting(key, value string) error
}

// Options are the settings a Registry needs, taken from config.Config by main.
type Options struct {
	// Settings persists the engine list. Load and Save fail without one.
	Settings Settings
	// Concurrency is GW42_UPSTREAM_CONCURRENCY: the in-flight request slots
	// each engine adapter gets.
	Concurrency int
	// UpstreamTimeoutSec is GW42_UPSTREAM_TIMEOUT; 0 means the default. See
	// UpstreamChatTimeout.
	UpstreamTimeoutSec int
}

// Registry is the set of configured engines and everything derived from them.
type Registry struct {
	settings    Settings
	concurrency int
	timeoutSec  int

	cache atomic.Pointer[engineCache]

	// probes is the probe cache, guarded by probeMu. probeGen counts
	// invalidations, also guarded by probeMu. A refresh records it when it
	// starts and stores its result only if it has not moved: a probe that was
	// already in flight when a pull or delete invalidated the cache read the
	// engine as it was before, and storing that would undo the invalidation
	// for another probeCacheTTL.
	probeMu  sync.Mutex
	probes   map[int]probeEntry
	probeGen uint64

	routeIdx        atomic.Pointer[routeIndex]
	routeRefreshing atomic.Bool
	// routeGen counts route-index invalidations, guarded by routeMu. A build
	// records it before probing and is stored only if it has not moved, so an
	// index assembled from probes taken before a pull or delete cannot replace
	// the stale marker that invalidation left behind. The check and the store
	// share the lock; an atomic counter alone would leave a gap between them.
	routeMu  sync.Mutex
	routeGen uint64
}

// New returns an empty Registry. Call Reload to load the saved engines.
func New(opts Options) *Registry {
	reg := &Registry{
		settings:    opts.Settings,
		concurrency: opts.Concurrency,
		timeoutSec:  opts.UpstreamTimeoutSec,
		probes:      map[int]probeEntry{},
	}
	reg.cache.Store(&engineCache{adapters: map[int]Engine{}})
	return reg
}

// SetEngines replaces the engine set with configs and ready-made adapters,
// without touching Settings. Adapters are keyed by engine ID; an ID missing
// from adapters has no adapter (as when NewEngine rejects a config). Tests
// use it to stand fake engines up; Reload is the production path.
func (reg *Registry) SetEngines(configs []Config, adapters map[int]Engine) {
	if adapters == nil {
		adapters = map[int]Engine{}
	}
	reg.cache.Store(&engineCache{engines: configs, adapters: adapters})
}

// SetRoutes publishes a route index mapping each model name to its engine IDs
// in priority order, as if every engine had just answered its probe. Like
// SetEngines, it is for tests and tools that know the fleet without probing.
func (reg *Registry) SetRoutes(byModel map[string][]int) {
	reg.storeRouteIndex(&routeIndex{byModel: byModel, built: time.Now(), probed: true}, reg.routeGeneration())
}

// NewAdapter returns the adapter for an oMLX or OpenAI-compatible engine with
// concurrency in-flight request slots.
func NewAdapter(cf Config, concurrency int) *OpenAICompatAdapter {
	return &OpenAICompatAdapter{cfg: cf, Limiter: NewLimiter(concurrency)}
}

// Config returns the engine's saved configuration.
func (a *OpenAICompatAdapter) Config() Config { return a.cfg }
