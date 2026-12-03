# oMLX Live Overview (phase 1) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A new Engines page (`/admin/engines`) showing live load and memory for each oMLX engine, plus an "oMLX memory" KPI tile on the dashboard.

**Architecture:** New package `internal/omlx` holds oMLX 0.7.x response types (copied from omlx-manager `client/types.go`) and a `Snapshot` that fetches four endpoints concurrently through `engine.OMLXJSON`, tolerating partial failure, behind a 2s per-engine cache. `internal/web` renders the page server-side and serves the same snapshot as JSON for polling.

**Tech Stack:** Go, gorilla/mux, html/template, vanilla JS, Org42 dark CSS tokens.

**Spec:** `docs/superpowers/specs/2026-12-03-omlx-control-plane-design.md` (Phase 1 section)

## Global Constraints

- oMLX target 0.7.x. `cache_efficiency` in `/api/status` is a **percent (0-100)**.
- Memory ceiling = `/v1/models/status` `final_ceiling` when > 0, else `/api/status` `model_memory_max`.
- tok/s and cache figures labelled "avg since start".
- Engines page default refresh 5s (options Off/5s/10s/30s/60s). Dashboard card keeps 10s.
- Snapshot cache TTL 2s per engine. Per-endpoint timeout ~2s. Dashboard tile budget ~1.5s.
- Admin API key never sent to the browser. All new routes: `IsAdmin` + `requirePasswordChanged`. JSON route returns 401 (not a redirect) without a session.
- Only `TypeOMLX` engines get tabs. Others go in the "Other engines" strip.
- Leave `engine.OMLXModelStatus` / `WithOMLXStatus` untouched in phase 1 (the Settings page still uses them).
- Test servers on a throwaway port, never 7100.

## Review Focus

1. oMLX slow (hangs past timeout): the dashboard still renders within budget, and the tile shows "—" / "Not answering". Test in Task 4.
2. Wrong API key (401 on admin routes, `/health` 200): the headline is "Key rejected", not "Not answering". Test in Task 1.
3. Older oMLX without `/admin/api/device-info` (404): only the device section shows "Not available on this oMLX version", the rest renders. Test in Task 1.
4. `?engine=` names a non-oMLX or unknown id: page falls back to the first oMLX tab, and the JSON route 404s. Test in Task 3.
5. Memory pressure disabled (`enabled:false`, zero soft/hard): no soft/hard markers, and the state is based on the ceiling alone. Test in Task 1.

---

### Task 1: `internal/omlx` types and Snapshot

**Files:**
- Create: `internal/omlx/types.go` (copied types plus a header naming omlx-manager `client/types.go` and oMLX 0.7.3)
- Create: `internal/omlx/snapshot.go`
- Test: `internal/omlx/snapshot_test.go` (fake oMLX via `httptest`, recorded-shape JSON)

**Interfaces:**
- Consumes: `engine.OMLXJSON(ctx, a *engine.OpenAICompatAdapter, method, path string, body, out any) error`, `engine.OMLXRequest` (for `/health` without caring about JSON), `*engine.UpstreamStatusError` (status code for 401/403/404).
- Produces:
  ```go
  type State string // "running" | "down" | "auth" (key rejected)
  type MemState string // "ok" | "soft" | "hard"
  type Check struct{ Path string; OK bool; Status int; LatencyMS int64; Err string }
  type LoadedModel struct {
      ID string; ResidentBytes int64; Pinned, Loading bool; LoadingForSec float64
      Active, Waiting, Prefilling, Generating int; IdleSeconds float64
  }
  type Overview struct {
      EngineID int; EngineName string; FetchedAt time.Time
      State State; Version string; UptimeSeconds float64
      Active, Waiting int; GenTPS, PrefillTPS, CachePct float64
      MemUsed, MemCeiling int64; PressureEnabled bool; SoftBytes, HardBytes int64
      PressureLevel string; Mem MemState
      Models []LoadedModel           // loaded or loading only, sorted by ResidentBytes desc
      Device *DeviceInfo             // nil when unavailable
      Checks []Check                 // /health, /v1/models, /api/status, /admin/api/activity
      Errors map[string]string       // section → message: "status","activity","models","device"
  }
  func Snapshot(ctx context.Context, id int, name string, a *engine.OpenAICompatAdapter) Overview
  func MemStateFor(used, ceiling, soft, hard int64, pressureEnabled bool) MemState
  ```

- [ ] **Step 1: Write failing tests** in `snapshot_test.go`:
  - `TestSnapshotHappyPath`: fake serves all endpoints. Assert `State=="running"`, `Version=="0.7.3"`, `CachePct==63` (percent passthrough from `cache_efficiency: 63.0`), `MemCeiling == final_ceiling`, the models list has only loaded/loading entries ordered by size, per-model `Generating`/`Prefilling` = len of the arrays, and `Device.ChipName` is set, with 4 checks all OK.
  - `TestSnapshotCeilingFallback`: `final_ceiling` 0 → `MemCeiling == model_memory_max`.
  - `TestSnapshotKeyRejected`: admin routes 401, `/health` 200 → `State=="auth"`.
  - `TestSnapshotDown`: server closed → `State=="down"`, no panic, `Errors` non-empty.
  - `TestSnapshotDeviceMissing`: device-info 404 → `Device==nil`, `Errors["device"]` contains "Not available on this oMLX version", `State=="running"`.
  - `TestSnapshotSlowEndpointBounded`: activity sleeps 5s → `Snapshot` returns in < 3s with `Errors["activity"]` set.
  - `TestMemStateFor` table: pressure disabled → "ok" below ceiling. Enabled: below soft → "ok", ≥soft → "soft", ≥hard → "hard". Disabled with used ≥ ceiling → "hard".
- [ ] **Step 2: Run** `go test ./internal/omlx/` → FAIL (package missing).
- [ ] **Step 3: Implement.** Fetch `/api/status`, `/admin/api/activity`, `/v1/models/status`, `/admin/api/device-info` concurrently (WaitGroup, per-call `context.WithTimeout` 2s), and time `/health` (no auth needed but harmless) and `/v1/models` for the checks. State: `/health` fails → "down". Any admin call returns 401/403 → "auth". Otherwise "running". A 404 on a section → "Not available on this oMLX version". `MemUsed` from activity `model_memory_used`, else status. `MemStateFor` is the **user contribution** (see executor note).
- [ ] **Step 4: Run** `go test ./internal/omlx/ -race` → PASS.
- [ ] **Step 5: Commit** `feat(omlx): types and concurrent live snapshot`.

### Task 2: Snapshot cache

**Files:**
- Create: `internal/omlx/cache.go`
- Test: `internal/omlx/cache_test.go`

**Interfaces:**
- Produces:
  ```go
  type Cache struct{ /* mu, ttl, entries map[int]entry, inflight map[int]chan struct{} */ }
  func NewCache(ttl time.Duration) *Cache
  func (c *Cache) Get(ctx context.Context, id int, name string, a *engine.OpenAICompatAdapter) Overview
  ```
- [ ] **Step 1: Failing tests:** `TestCacheReusesWithinTTL` (two Gets within TTL → fake saw one `/api/status`), `TestCacheRefetchesAfterTTL` (ttl 10ms, sleep 20ms → two), `TestCacheCoalescesConcurrent` (10 goroutines → one fetch).
- [ ] **Step 2: Run** → FAIL.
- [ ] **Step 3: Implement.** Concurrent callers for the same id wait on the in-flight fetch. The fetch runs with its own `context.Background()`-derived timeout so one caller cancelling doesn't poison the others. A caller whose ctx ends first returns the last cached value, or an Overview with `State "down"` and `Errors["status"]="timed out"`.
- [ ] **Step 4: Run** `go test ./internal/omlx/ -race` → PASS.
- [ ] **Step 5: Commit** `feat(omlx): per-engine snapshot cache`.

### Task 3: Engines page and overview JSON

**Files:**
- Modify: `internal/web/server.go` (Server gets `omlx *omlx.Cache`, built in `New` with `omlx.NewCache(2*time.Second)`. Routes `GET /admin/engines`, `GET /admin/engines/{id:[0-9]+}/overview.json`)
- Create: `internal/web/engines_page.go` (handlers + `EnginesData`)
- Modify: `internal/web/pages.go:186` (add `"engines"` to `pageTemplates`)
- Create: `templates/engines.html`
- Modify: `templates/base.html` (sidebar "Engines" item between Dashboard and Settings, active on `hasPrefix .CurrentPath "/admin/engines"`, with a server/stack icon)
- Modify: `static/css/…` (the stylesheet the dashboard uses): memory bar (`.mem-bar`, `.mem-fill.is-soft/.is-hard`, soft/hard markers), engine tabs
- Test: `internal/web/engines_page_test.go`

**Interfaces:**
- Consumes: `omlx.Cache.Get`, `omlx.Overview`, `ws.engines.Configs()`, `ws.engines.OMLXEngine(id)`, `ws.engines.NoOMLXEngineError(fallback)`, `ws.engines.ProbeSnapshot()` for the other-engines strip, `adminGet` / `withOMLXEngine`-style helpers from `omlx_test.go`.
- Produces:
  ```go
  type EnginesData struct {
      BaseData
      Tabs     []engine.Config   // oMLX engines only
      Selected int               // engine ID, 0 when none
      Overview *omlx.Overview    // nil when no oMLX engine
      Others   []OtherEngine     // {Name, Type string; Up bool}
      Empty    string            // empty-state message (NoOMLXEngineError wording)
  }
  ```
- [ ] **Step 1: Failing tests:**
  - `TestEnginesPageRendersOMLXTabsOnly`: one oMLX plus one OpenAI-compatible engine → body has the oMLX name in `.engine-tabs`, the compat name in the other-engines strip and not in the tabs, and "avg since start" present.
  - `TestEnginesPageUnknownEngineFallsBack`: `?engine=99` → 200, first oMLX tab selected.
  - `TestEnginesPageEmptyState`: no oMLX, one compat → body contains the `NoOMLXEngineError` text.
  - `TestEnginesPageRequiresAdmin`: no session → 302 to `/`.
  - `TestOverviewJSON`: 200, decodes to `omlx.Overview`, and the body does **not** contain the API key string.
  - `TestOverviewJSONNonOMLX404`: compat engine id → 404. Unknown id → 404.
  - `TestOverviewJSONNoSession401`.
- [ ] **Step 2: Run** `go test ./internal/web/ -run 'EnginesPage|OverviewJSON'` → FAIL.
- [ ] **Step 3: Implement** handlers and template. The template server-renders the full overview (headline, load row, memory bar, loaded models, device, checks, "last updated"). An inline script polls `overview.json` on the selected interval (default 5000) and re-renders the sections in place. On a fetch failure it dims the sections and keeps the last values with "last updated Xs ago". Tabs are links `?engine={id}`. Format bytes with `engine.FormatBytes` (template func if not already registered).
- [ ] **Step 4: Run** `go test ./internal/web/ -race` → PASS. Also `go test ./...`.
- [ ] **Step 5: Commit** `feat(web): Engines page with live oMLX overview`.

### Task 4: Dashboard "oMLX memory" KPI tile

**Files:**
- Create: `internal/web/omlx_tile.go`
- Modify: `internal/web/pages.go` (`DashboardData.OMLXTile OMLXTile`)
- Modify: `internal/web/handlers.go:126+` (`handleAdminPanel` fills it)
- Modify: `templates/dashboard.html` (5th tile in `.kpi-grid`, wrapped in `<a href="/admin/engines">`)
- Test: `internal/web/omlx_tile_test.go`

**Interfaces:**
- Produces:
  ```go
  type OMLXTile struct{ Has bool; Value, Note string; Alert bool }
  func (ws *Server) buildOMLXTile(ctx context.Context) OMLXTile // ctx carries the 1.5s budget
  ```
- [ ] **Step 1: Failing tests:**
  - `TestOMLXTileSums`: two fake oMLX engines → Value is `FormatBytes(used1+used2) + " / " + FormatBytes(ceil1+ceil2)` with the percent, and Note is `"N active · M waiting"`.
  - `TestOMLXTileAlertOnSoftOrDown`: one engine past soft → `Alert`. Engine down → `Alert`, Note "Not answering".
  - `TestOMLXTileNoEngine`: Value "—", Note "No oMLX engine", not `Has`.
  - `TestDashboardFastWhenOMLXHangs`: fake hangs 5s → `GET /admin/panel` returns 200 in < 3s, and the tile shows "—".
- [ ] **Step 2: Run** → FAIL.
- [ ] **Step 3: Implement.** Use `ws.omlx.Get` for each oMLX engine concurrently under `context.WithTimeout(r.Context(), 1500*time.Millisecond)`. Engines missing at the deadline count as not answering.
- [ ] **Step 4: Run** `go test ./internal/web/ -race` and `go test ./...` → PASS.
- [ ] **Step 5: Commit** `feat(web): oMLX memory tile on the dashboard`.

### Task 5: Docs and live check

**Files:**
- Modify: `README.md` (console section: Engines page, what it shows, oMLX 0.7.x endpoints used)

- [ ] **Step 1:** Update README.
- [ ] **Step 2:** `gofmt -l .` (empty), `go vet ./...`, `go test -race ./...`, `golangci-lint run` → all clean.
- [ ] **Step 3:** Run gateway on a throwaway port (not 7100) against the live oMLX. Check `/admin/engines` and the dashboard tile in dark and light themes. Screenshot.
- [ ] **Step 4: Commit** `docs: Engines page in README`.
