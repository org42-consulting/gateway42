package engine

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"
)

// Model-aware engine routing.
//
// Before this, every completion went to the first engine of the preferred
// type (or the first engine of any type), and the request's "model" field was read only for the
// audit log. Multiple engines could be registered and listed but only one was
// ever reachable, so asking for a model held by the second engine produced a
// confusing "model not found" from the *first* one.
//
// Routing is probe-derived: the index is built from what each engine reports
// via ListModels, so no extra configuration is needed and a model pulled onto
// any engine becomes routable as soon as the index refreshes. When several
// engines serve the same model name, the index stores an ordered list of them
// — one entry per engine, in the order the engines were added to the settings
// list. That order is the priority: the engine added first is the primary,
// the rest are failover targets, and the handler walks the list trying each
// engine until one succeeds (see RouteModel). List order rather than
// engine ID keeps the choice deterministic and lets the settings list alone
// decide who serves a model first.

// routeIndexTTL is deliberately longer than probeCacheTTL: the set of models an
// engine holds changes only on an explicit pull or delete, both of which call
// invalidateProbes and mark this index stale with it. Stale, not gone —
// the previous index keeps routing while a refresh runs, because a model miss
// against a stale index is re-checked against a fresh build before it can
// become a 404 (see SelectEngine).
const routeIndexTTL = 60 * time.Second

// ownIDsTimeout bounds the extra call that finds the own IDs of aliased oMLX
// models. It is below the 2 seconds a model miss waits for a rebuild, so a
// slow answer costs that request only the extra names, not its whole index.
const ownIDsTimeout = time.Second

type routeIndex struct {
	// byModel maps a model name to the IDs of the engines serving it, in
	// engine insertion order (the settings-list order): the first ID is the
	// primary, the rest are failover targets for it. Route aliases (the
	// Claude-shaped names a Claude Desktop config exports) map like a model
	// name: look them up under engine.RouteAliasModel.
	byModel map[string][]int
	built   time.Time
	// probed is true when at least one engine answered. An index that is
	// empty because every engine is unreachable must not be read as "that
	// model does not exist".
	probed bool
}

// routeGeneration returns the current invalidation count, to be passed
// to storeRouteIndex once the index built after reading it is ready.
func (reg *Registry) routeGeneration() uint64 {
	reg.routeMu.Lock()
	defer reg.routeMu.Unlock()
	return reg.routeGen
}

// storeRouteIndex publishes idx unless the index has been invalidated since
// gen was read.
func (reg *Registry) storeRouteIndex(idx *routeIndex, gen uint64) {
	reg.routeMu.Lock()
	defer reg.routeMu.Unlock()
	if reg.routeGen == gen {
		reg.routeIdx.Store(idx)
	}
}

// buildRouteIndex probes every configured engine and assembles the index.
// Callers must not hold reg.probeMu.
//
// The probes run in parallel, but the index is assembled in engine-list
// order: each engine's model list is recorded by position, and the position
// — not the completion time of its probe — decides where those models land.
// The settings list is ordered by when the engines were added, so this makes
// "added first" the priority: the first engine in the list is first in every
// model's list and therefore primary, the rest are its failover targets.
func (reg *Registry) buildRouteIndex(ctx context.Context) *routeIndex {
	engines := reg.Configs()
	idx := &routeIndex{byModel: make(map[string][]int), built: time.Now()}

	// modelsByPos[i] holds the models engines[i] reported, or nil when that
	// engine has no adapter or answered down. A positional slice rather than
	// a map keyed by ID: the slice carries the ordering in the probe results
	// themselves, so the assembly pass below is a plain ordered walk.
	modelsByPos := make([][]string, len(engines))
	// ownIDsByPos[i] holds the further names engines[i] answers to without
	// listing them: see omlxOwnIDs.
	ownIDsByPos := make([][]string, len(engines))

	var mu sync.Mutex
	var wg sync.WaitGroup
	for pos, e := range engines {
		adapter := reg.Adapter(e.ID)
		if adapter == nil {
			continue
		}
		wg.Add(1)
		go func(pos, id int, ad Engine) {
			defer wg.Done()
			pd := reg.Probe(id, ad)
			if !pd.Status {
				return
			}
			mu.Lock()
			idx.probed = true
			modelsByPos[pos] = pd.Models
			mu.Unlock()

			// After the listed names are in, so that a slow or failing
			// answer here never costs them their route.
			if a, ok := ad.(*OpenAICompatAdapter); ok && IsOMLX(a) {
				idCtx, cancel := context.WithTimeout(ctx, ownIDsTimeout)
				ids := omlxOwnIDs(idCtx, a, pd.Models)
				cancel()
				mu.Lock()
				ownIDsByPos[pos] = ids
				mu.Unlock()
			}
		}(pos, e.ID, adapter)
	}

	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		// Partial index. Probes still running will land in the probe cache
		// and be picked up by the next rebuild.
	}

	// One lock at the end: the walk sees a consistent snapshot even if a
	// probe cut off by ctx is still landing its result.
	mu.Lock()
	defer mu.Unlock()
	for pos, models := range modelsByPos {
		if models == nil {
			continue
		}
		id := engines[pos].ID
		for _, name := range slices.Concat(models, ownIDsByPos[pos]) {
			if hasEngine(idx.byModel[name], id) {
				// The same engine twice for one model — a duplicated entry in
				// an upstream ListModels response. Keep only the first
				// occurrence: a failover list offering the same engine twice
				// would re-try an engine that already refused the request.
				continue
			}
			idx.byModel[name] = append(idx.byModel[name], id)
		}
	}
	return idx
}

// hasEngine reports whether id already appears in ids, so a model's engine
// list never holds the same engine twice. Engine lists are short, so a
// linear scan is plenty.
func hasEngine(ids []int, id int) bool {
	for _, existing := range ids {
		if existing == id {
			return true
		}
	}
	return false
}

// rebuildRouteIndex builds a fresh index and publishes it, unless the index
// was invalidated while it was being assembled. gen is read before the build
// starts, which is what makes storeRouteIndex's staleness check meaningful.
func (reg *Registry) rebuildRouteIndex(ctx context.Context) *routeIndex {
	gen := reg.routeGeneration()
	idx := reg.buildRouteIndex(ctx)
	reg.storeRouteIndex(idx, gen)
	return idx
}

// currentRouteIndex returns the index, rebuilding synchronously only when there
// is nothing to serve. A stale index is returned immediately and refreshed in
// the background, so routing never blocks a request on a slow engine twice.
func (reg *Registry) currentRouteIndex() *routeIndex {
	idx := reg.routeIdx.Load()
	if idx == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return reg.rebuildRouteIndex(ctx)
	}
	if time.Since(idx.built) > routeIndexTTL {
		reg.RefreshRoutesAsync()
	}
	return idx
}

// RefreshRoutesAsync rebuilds the index off the request path, at most one
// rebuild at a time.
func (reg *Registry) RefreshRoutesAsync() {
	if !reg.routeRefreshing.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer reg.routeRefreshing.Store(false)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		reg.rebuildRouteIndex(ctx)
	}()
}

// InvalidateRoutes marks the index stale so the next lookup revalidates
// it, and bumps the generation so in-flight builds assembled from pre-change
// probes are rejected by storeRouteIndex. The previous index stays published:
// dropping it forced the next routed request through a synchronous rebuild,
// paying for every engine's probe on the request path. A copy is stored with
// built zeroed rather than idx.built assigned in place — readers hold the old
// pointer and must not see a struct mutate underneath them.
//
// Called alongside invalidateProbes whenever engines or models change.
func (reg *Registry) InvalidateRoutes() {
	reg.routeMu.Lock()
	defer reg.routeMu.Unlock()
	reg.routeGen++
	if idx := reg.routeIdx.Load(); idx != nil {
		stale := *idx
		stale.built = time.Time{}
		reg.routeIdx.Store(&stale)
	}
}

// DefaultEngine is the pre-routing behaviour, kept for requests that name no
// model and as the fallback when nothing has been successfully probed.
func (reg *Registry) DefaultEngine() Engine {
	if omlx := reg.AdaptersByType(TypeOMLX); len(omlx) > 0 {
		return omlx[0]
	}
	if engines := reg.Configs(); len(engines) > 0 {
		return reg.Adapter(engines[0].ID)
	}
	return nil
}

// RouteErr distinguishes "nothing is configured" from "that model is not on any
// engine", which map to different HTTP statuses.
type RouteErr int

const (
	RouteOK RouteErr = iota
	RouteNoEngines
	RouteModelNotFound
)

// RouteModel returns all engines that hold the requested model, in
// priority order (insertion order). The handler iterates this list, trying
// each engine until one succeeds. This enables failover: if the primary
// engine is down or at its concurrency cap, the next engine with the same
// model serves the request.
//
// Returns nil if no reachable engine reports the model (handler responds 404).
// Returns an empty slice (not nil) if engines are configured but none
// currently reports this model.
func (reg *Registry) RouteModel(ModelName string) []Engine {
	if len(reg.Configs()) == 0 {
		// Nothing is configured, so there is no reachable engine that could
		// report the model.
		return nil
	}
	idx := reg.currentRouteIndex()
	engines := reg.enginesForModel(idx, ModelName)
	if len(engines) > 0 {
		return engines
	}

	// A miss against a stale index is not an answer yet: the model may have
	// been pulled a moment ago, and invalidation marked rather than erased
	// the index precisely so this path could re-check (same reasoning as
	// SelectEngine). A miss against a fresh index skips this entirely, so
	// the common unknown-model request still costs nothing.
	if time.Since(idx.built) > routeIndexTTL {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		idx = reg.rebuildRouteIndex(ctx)
		cancel()
		if engines := reg.enginesForModel(idx, ModelName); len(engines) > 0 {
			return engines
		}
	}

	if !idx.probed {
		// Every engine is unreachable: the index is empty for reasons that
		// have nothing to do with the model name, so no reachable engine
		// reports it — we cannot even confirm it is absent.
		return nil
	}
	// At least one engine answered its probe and none of them holds the
	// model: a definitive miss, which the handler maps to a 404.
	return []Engine{}
}

// enginesForModel resolves a model's ordered engine-ID list from the index to
// live adapters, preserving priority order and dropping IDs whose adapter no
// longer exists (an engine deleted after the index was built). Returns nil
// when the index has no list for the model. A route alias (a Claude Desktop
// config entry's Claude-shaped name) resolves to the local model it names —
// the gateway never holds the alias itself, only the model behind it.
func (reg *Registry) enginesForModel(idx *routeIndex, ModelName string) []Engine {
	ids := idx.byModel[RouteAliasModel(ModelName)]
	if len(ids) == 0 {
		return nil
	}
	engines := make([]Engine, 0, len(ids))
	for _, id := range ids {
		if a := reg.Adapter(id); a != nil {
			engines = append(engines, a)
		}
	}
	return engines
}

// SelectEngine resolves the engine that should serve a completion for model.
//
// An unknown model is a 404 only when at least one engine answered its probe;
// if every engine is unreachable the index is empty for reasons that have
// nothing to do with the model name, so we fall back to the default engine and
// let the upstream failure surface as a 502.
//
// Both completion routes route with RouteModel, so a busy primary
// falls through to the next engine holding the model. acquireEngine (the
// Anthropic route) consults this single-engine path only when that list is
// empty, for its default-engine, 404 and 502 answers.
func (reg *Registry) SelectEngine(model string) (Engine, RouteErr) {
	if len(reg.Configs()) == 0 {
		return nil, RouteNoEngines
	}
	if model == "" {
		if e := reg.DefaultEngine(); e != nil {
			return e, RouteOK
		}
		return nil, RouteNoEngines
	}

	idx := reg.currentRouteIndex()
	if ids := idx.byModel[RouteAliasModel(model)]; len(ids) > 0 {
		for _, id := range ids {
			if a := reg.Adapter(id); a != nil {
				return a, RouteOK
			}
		}
	}

	// A miss against a stale index is not an answer yet: the model may have
	// been pulled a moment ago, and invalidation marked rather than erased the
	// index precisely so this path could re-check instead of rebuild-everything.
	// A zero built (just invalidated) qualifies, since time.Since on the zero
	// time is enormous. A miss against a fresh index skips this entirely and
	// 404s, so the common unknown-model request still costs nothing.
	if time.Since(idx.built) > routeIndexTTL {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		idx = reg.rebuildRouteIndex(ctx)
		cancel()
		if ids := idx.byModel[RouteAliasModel(model)]; len(ids) > 0 {
			for _, id := range ids {
				if a := reg.Adapter(id); a != nil {
					return a, RouteOK
				}
			}
		}
	}

	if !idx.probed {
		slog.Warn("routing: no engine probed successfully, using default",
			"model", model)
		if e := reg.DefaultEngine(); e != nil {
			return e, RouteOK
		}
		return nil, RouteNoEngines
	}
	return nil, RouteModelNotFound
}
