# oMLX Models and Usage tabs (phases 2+3) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Add Models and Usage tabs to the Engines page: full model management (async load with fit preview, pin/fav/hide/delete, everyday + advanced per-model settings, Hugging Face download) and oMLX usage with a "Via gateway42" comparison.

**Architecture:** New `internal/omlx` fetch helpers wrap the oMLX model, settings and usage endpoints. `internal/web` adds one server-rendered page per tab, an HTML list fragment the Models tab re-fetches after each action, JSON action endpoints behind the existing CSRF middleware, and an in-memory record of failed async loads. Settings' model section shrinks to a link.

**Tech Stack:** Go, gorilla/mux, html/template, vanilla JS, Org42 CSS tokens.

**Spec:** `docs/superpowers/specs/2026-12-03-omlx-models-usage-design.md` (parent: `2026-12-03-omlx-control-plane-design.md`)

## Global Constraints

- **Do not commit** (user instruction, 2026-12-03). Every task ends with the work left uncommitted on `feat/omlx-overview`.
- `cache_efficiency` in `/admin/api/usage` is a **0-1 fraction** (×100 for display). `include_details=true` must be sent.
- Usage ranges: `today, yesterday, 7d, 30d, 90d, month`, default `7d`, unknown → `7d`.
- Load: async, 10 min timeout, answers 202. List polls every 2s while any model is loading.
- Everyday settings: temperature 0–2 step 0.05 · top_p 0–1 step 0.01 · top_k integer ≥ 0 · repetition_penalty 0.5–2 step 0.01 · max_tokens integer ≥ 1 · max_context_window integer ≥ 1 · is_default bool. Empty everyday field → `null`.
- Advanced excludes `is_pinned`, `is_favorite`, `is_hidden`. Save sends only changed keys.
- Delete and Reset confirm in place (two-step button), never `confirm()`.
- No inline `style=` in templates (`TestTemplatesHaveNoInlineStyles`). Light and dark themes.
- Every model POST logs `slog.Info("omlx admin action", "engine", id, "action", a, "model", m, "ok", ok)`.
- After a successful model action: `ws.omlx.Invalidate(id)`.
- Test servers on a throwaway port, never 7100.

## Review Focus

1. Model ids with `/`, spaces or `%` (e.g. `mlx-community/Qwen3-8B-4bit`): every oMLX path escapes them (`url.PathEscape`) and they round-trip through form values and the fragment. Test in Task 1 (`TestModelActionEscapesID`) and Task 3.
2. Two admins press Load on the same model: only one oMLX load call while one is in flight. Test in Task 3 (`TestLoadTwiceOneCall`).
3. The admin navigates away mid-load: the load continues server-side (not tied to the request context). Test in Task 3 (`TestLoadSurvivesRequestCancel`).
4. Advanced value typed as text for a numeric key ("4" for `turboquant_kv_bits`): sent as the current value's JSON type (number), not a string. Test in Task 4 (`TestSaveKeepsAdvancedTypes`).
5. Usage day with zero tokens everywhere: the heatmap shows all `.hm-0`, with no divide-by-zero. Test in Task 6 (`TestHeatBucketsZero`).

---

### Task 1: `internal/omlx` model, settings and usage helpers

**Files:**
- Create: `internal/omlx/models.go`, `internal/omlx/usage.go`
- Modify: `internal/omlx/cache.go` (add `Invalidate`), `internal/omlx/types.go` (usage types)
- Test: `internal/omlx/models_test.go`, `internal/omlx/usage_test.go`

**Interfaces:**
- Produces:
  ```go
  func Models(ctx context.Context, a *engine.OpenAICompatAdapter) (ModelsStatus, error)          // GET /v1/models/status
  func ModelAction(ctx context.Context, a *engine.OpenAICompatAdapter, action, id string) error   // load|unload → POST /v1/models/{id}/{action}; delete → DELETE /admin/api/hf/models/{id}; pin|unpin|favorite|unfavorite|hide|unhide → PUT settings {is_pinned|is_favorite|is_hidden: bool}
  func ModelSettings(ctx context.Context, a *engine.OpenAICompatAdapter, id string) (map[string]any, error) // PUT {} → .settings
  func SaveModelSettings(ctx context.Context, a *engine.OpenAICompatAdapter, id string, changes map[string]any) error // PUT changes
  func ResetModelSettings(ctx context.Context, a *engine.OpenAICompatAdapter, id string) error   // POST …/settings/reset
  func GetUsage(ctx context.Context, a *engine.OpenAICompatAdapter, rng string) (Usage, error)   // GET /admin/api/usage?range=R&include_details=true
  func NormalizeRange(r string) string                                                            // unknown → "7d"
  var UsageRanges = []string{"today", "yesterday", "7d", "30d", "90d", "month"}
  var ErrUnknownAction = errors.New("unknown model action")
  func (c *Cache) Invalidate(id int)
  // types.go: UsageTotals, UsageModel{ModelID; UsageTotals}, HeatRow{Date; Tokens []int64}, DailyRow{Date; UsageTotals},
  // Usage{Range, Start, End, Timezone string; RetentionDays int; Enabled, Available bool; Totals UsageTotals; Models []UsageModel; Heatmap []HeatRow; Daily []DailyRow}
  ```
  `Enabled` decodes `enabled` with a default of true when the field is absent (older oMLX): use `*bool` internally.

- [ ] **Step 1: Failing tests:**
  - `TestModelsDecodesAll`: fake `/v1/models/status` with 3 models (one hidden, one favourite) → 3 returned, `LoadSecondsPerGb` decoded.
  - `TestModelActionCalls` (table): each action → the expected `METHOD path` and body recorded by the fake. pin → `PUT /admin/api/models/m/settings {"is_pinned":true}`, unhide → `{"is_hidden":false}`, delete → `DELETE /admin/api/hf/models/m`, load → `POST /v1/models/m/load`. Unknown → `ErrUnknownAction`, no call.
  - `TestModelActionEscapesID`: id `mlx-community/Qwen3 8B%` → the fake sees `r.URL.EscapedPath()` containing `mlx-community%2FQwen3%208B%25`.
  - `TestModelSettingsReadsViaEmptyPut`: method PUT, body `{}`, returns the `.settings` map.
  - `TestSaveModelSettingsSendsOnlyChanges`: body equals the changes map exactly (`{"temperature":0.7,"top_k":null}`).
  - `TestGetUsage`: query has `range=30d&include_details=true`, `Totals.CacheEfficiency == 0.99` (fraction kept), 2 models, 7 daily rows. Absent `enabled` → `Enabled == true`, and `enabled:false` → false.
  - `TestNormalizeRange`: `"30d"→"30d"`, `""→"7d"`, `"1y"→"7d"`.
  - `TestCacheInvalidate`: Get, Invalidate, Get → 2 fetches.
- [ ] **Step 2: Run** `go test ./internal/omlx/` → FAIL (undefined).
- [ ] **Step 3: Implement.** Use `engine.OMLXJSON`. Load uses a 10-minute context set by the caller (don't impose one here). The others get 15s inside the helper when ctx has no deadline.
- [ ] **Step 4: Run** `go test -race ./internal/omlx/` → PASS.
- [ ] **Step 5:** Leave uncommitted.

### Task 2: Engine tabs shell

**Files:**
- Modify: `internal/web/engines_page.go` (extract `ws.enginesPageData(w, r) (EnginesData, bool)`: auth, tabs, selection, empty state. Add `Tab string` to `EnginesData`)
- Modify: `templates/engines.html` (`{{define "engine-tabs-nav"}}` with Overview · Models · Usage links. The engine tabs keep the current tab's path)
- Test: `internal/web/engines_tabs_test.go`

**Interfaces:**
- Produces: `func (ws *Server) enginesPageData(w http.ResponseWriter, r *http.Request) (EnginesData, bool)` (false = already answered with a redirect). `EnginesData.Tab` ∈ `"overview"|"models"|"usage"`. Template block `engine-tabs-nav`. Tab paths: `/admin/engines`, `/admin/engines/models`, `/admin/engines/usage`.
- [ ] **Step 1: Failing tests:** `TestEngineTabsNav`: on `/admin/engines?engine=1` the body has links `href="/admin/engines/models?engine=1"` and `href="/admin/engines/usage?engine=1"`, with Overview `aria-current="page"`. `TestSidebarActiveOnSubTabs`: `/admin/engines/models` renders the sidebar Engines link with `aria-current="page"` (needs Task 3's route, so run after Task 3 or stub the route with Overview data).
- [ ] **Step 2: Run** → FAIL.
- [ ] **Step 3: Implement.** Overview keeps its behaviour. Existing phase-1 tests must stay green.
- [ ] **Step 4: Run** `go test ./internal/web/ -run 'Engine|Overview'` → PASS.
- [ ] **Step 5:** Leave uncommitted.

### Task 3: Models tab, list fragment, actions, async load

**Files:**
- Create: `internal/web/engines_models.go`, `templates/engines_models.html` is not needed: add `{{define "models-tab"}}` and `{{define "models-list"}}` to `templates/engines.html`
- Modify: `internal/web/server.go` (routes, a `loads *loadTracker` field), `static/gateway42.css`
- Test: `internal/web/engines_models_test.go`

**Interfaces:**
- Consumes: Task 1 helpers, `Cache.Invalidate`, Task 2 `enginesPageData`.
- Produces:
  ```go
  type ModelRow struct{ ID, Size, Context, LastUsed, LoadErr string; SizeBytes int64; Loaded, Loading, Pinned, Favorite, Hidden, Helper bool; LoadingFor string }
  type ModelsView struct{ EngineID int; Rows []ModelRow; HiddenCount int; ShowHidden bool; MemUsed, MemCeiling int64; SecPerGB float64; AnyLoading bool; Err string }
  func buildModelsView(ms omlx.ModelsStatus, showHidden bool, loadErrs map[string]string, now time.Time) ModelsView // order: favourites, then loaded/loading, then name (case-insensitive)
  type loadTracker struct{ /* mu; inflight map[key]bool; errs map[int]map[string]string */ }
  func (lt *loadTracker) Start(id int, model string, run func(context.Context) error) bool // false when already in flight; run gets context.Background()+10m
  func (lt *loadTracker) Errors(id int) map[string]string
  func (lt *loadTracker) Dismiss(id int, model string)
  ```
  Routes: `GET /admin/engines/models`, `GET /admin/engines/{id}/models`, `POST /admin/engines/{id}/models/action` (form `model`, `action`). JSON `{"ok":bool,"message":string}`. 202 for load, 409 when that load is already running, 400 for an unknown action or empty model, 404 for a non-oMLX id, 502 with oMLX's message on an upstream error.
- [ ] **Step 1: Failing tests:**
  - `TestBuildModelsViewOrder`: favourite+unloaded first, then loaded, then alpha. Hidden excluded with `HiddenCount==1`, and included when `showHidden`.
  - `TestModelsTabRenders`: page lists model ids, `Show hidden (1)`, a fit-preview data attribute `data-size-bytes`, memory summary, sidebar active.
  - `TestModelActionPosts`: pin → fake saw `PUT …/settings {"is_pinned":true}`, JSON ok, and the overview cache was invalidated (a following Overview fetch hits oMLX again).
  - `TestModelActionNeedsCSRF`: through `setupRouter()`, no token → 403. Without a session → 401.
  - `TestLoadReturns202WhileOMLXHangs`: fake load hangs 5s → handler answers 202 in < 500ms.
  - `TestLoadTwiceOneCall`: two posts while the first hangs → second 409, the fake saw one load call.
  - `TestLoadSurvivesRequestCancel`: request ctx cancelled right after 202 → the fake still receives the load and it completes.
  - `TestFailedLoadShownOnRow`: fake load returns 500 `{"detail":"out of memory"}` → after completion the fragment row shows `Load failed: out of memory`. `dismiss` clears it.
  - `TestModelIDWithSlashRoundTrips`: model `mlx-community/Qwen3-8B-4bit` renders in the fragment and its action reaches the fake escaped.
- [ ] **Step 2: Run** `go test ./internal/web/ -run 'Models|ModelAction|Load|ModelID'` → FAIL.
- [ ] **Step 3: Implement.** Fragment JS (inline in the `scripts` block, Models tab only):
  - Action buttons POST `FormData` with header `X-CSRF-Token` from `meta[name=csrf-token]`, then re-fetch the fragment.
  - Polling every 2000ms while `[data-any-loading="true"]`.
  - Load opens the inline fit preview, computed in JS from `data-size-bytes`, `data-mem-used`, `data-mem-ceiling` and `data-sec-per-gb` (copy: "Needs ≈ X GB, free Y GB of Z GB, ≈ N s to load", plus the warn line "oMLX may unload idle, unpinned models to make room" when X > free), then Confirm/Cancel.
  - Delete uses a two-step "Delete → Confirm delete / Cancel".
  - Log every action with `slog.Info` as in Global Constraints.
- [ ] **Step 4: Run** `go test -race ./internal/web/` → PASS.
- [ ] **Step 5:** Leave uncommitted.

### Task 4: Per-model settings panel

**Files:**
- Create: `internal/web/engines_model_settings.go`
- Modify: `templates/engines.html` (`{{define "model-settings"}}`), `internal/web/server.go` (routes), `static/gateway42.css`
- Test: `internal/web/engines_model_settings_test.go`

**Interfaces:**
- Consumes: `omlx.ModelSettings`, `omlx.SaveModelSettings`, `omlx.ResetModelSettings`.
- Produces:
  ```go
  type SettingField struct{ Key, Label, Kind string; Value any; Min, Max, Step string } // Kind: "number","integer","bool","text","json"
  type SettingsView struct{ EngineID int; Model string; Everyday, Advanced []SettingField; Err string }
  var everydayKeys = []SettingField{ /* temperature, top_p, top_k, repetition_penalty, max_tokens, max_context_window, is_default with the limits from Global Constraints */ }
  func buildSettingsView(id int, model string, s map[string]any) SettingsView // Advanced = other keys minus is_pinned/is_favorite/is_hidden, sorted
  func validateChanges(cur map[string]any, changes map[string]any) (map[string]any, error) // everyday: range-checked; advanced: coerced to cur[k]'s JSON type; unknown keys rejected
  ```
  Routes: `GET /admin/engines/{id}/models/settings?model=M` (fragment), `POST …/settings` (form `model`, `changes` JSON), `POST …/settings/reset` (form `model`).
- [ ] **Step 1: Failing tests:**
  - `TestSettingsViewSplit`: everyday has 7 fields in the given order. Advanced holds the other keys sorted, without `is_pinned`, `is_favorite` or `is_hidden`, with Kind from the value type (bool→"bool", float→"number", nil→"text", []any→"json").
  - `TestSaveSendsOnlyChanged`: post `changes={"temperature":0.7}` → the fake's PUT body is exactly `{"temperature":0.7}`.
  - `TestSaveRejectsOutOfRange`: `{"top_p":1.5}` → 400, no PUT.
  - `TestSaveKeepsAdvancedTypes`: `{"turboquant_kv_bits":"4"}` with current value 8 (number) → PUT `{"turboquant_kv_bits":4}`. `{"mtp_enabled":"true"}` with current bool → `true`.
  - `TestSaveEmptyEverydayIsNull`: `{"top_k":""}` → `{"top_k":null}`.
  - `TestSaveRejectsUnknownKey`: `{"nope":1}` → 400.
  - `TestResetPosts`: fake saw `POST …/settings/reset`.
  - `TestSettingsNeedCSRF`: no token → 403.
- [ ] **Step 2: Run** → FAIL.
- [ ] **Step 3: Implement.** The panel loads under its row via fetch. "Advanced" is a `<details>` (closed) with a filter input that hides non-matching rows. The JS builds the diff against `data-initial` (a JSON attribute on each input) and posts only changed keys. Reset is two-step.
- [ ] **Step 4: Run** `go test -race ./internal/web/` → PASS.
- [ ] **Step 5:** Leave uncommitted.

### Task 5: Hugging Face search/download moves to Models, Settings shows a link

**Files:**
- Create: `static/js/hf-download.js` (the existing `setTone`, `startSearch`, `showSearchPage`, `startPullSearchResult`, moved from `templates/settings.html`. The engine id comes from `#pull-engine`, which on Models is a hidden input with the selected id. On success, call `window.onModelDownloaded?.()` instead of "Reload the page")
- Modify: `templates/engines.html` (HF section in `models-tab`, `<script src="/static/js/hf-download.js">`), `templates/settings.html` (remove the HF section and its JS. In the engines table, oMLX engines show `<a href="/admin/engines/models?engine={{.ID}}">Manage models →</a>` instead of tag actions. Non-oMLX engines keep their model tags)
- Modify: `internal/web/tmpl_render_check_test.go` (expectations follow the move)
- Test: `internal/web/engines_models_test.go` (`TestModelsTabHasHFSearch`), `tmpl_render_check_test.go`

**Interfaces:** Consumes the existing `/admin/omlx-search` and `/admin/omlx-download-stream` handlers unchanged.
- [ ] **Step 1: Update tests first:**
  - `TestModelsTabHasHFSearch`: Models page contains `id="search-model-name"`, `src="/static/js/hf-download.js"`, and `id="pull-engine"` with `value="1"`.
  - In `tmpl_render_check_test.go`: replace the `omlx-model-action` expectations with `href="/admin/engines/models?engine=1"` and `href="/admin/engines/models?engine=3"`. Assert `search-model-name` is absent from Settings and that `qwen3-coder` (non-oMLX) still renders as a tag.
- [ ] **Step 2: Run** → FAIL.
- [ ] **Step 3: Implement** the move.
- [ ] **Step 4: Run** `go test ./internal/web/` → PASS (including `download_csrf_test.go` unchanged).
- [ ] **Step 5:** Leave uncommitted.

### Task 6: Usage tab

**Files:**
- Create: `internal/web/engines_usage.go`
- Modify: `templates/engines.html` (`{{define "usage-tab"}}`), `internal/web/server.go` (route), `static/gateway42.css` (`.hm-0`…`.hm-4`, usage tables)
- Test: `internal/web/engines_usage_test.go`

**Interfaces:**
- Consumes: `omlx.GetUsage`, `omlx.NormalizeRange`, `omlx.UsageRanges`, `ws.store.UsageByClient(since string) ([]store.UsageRow, error)` (rows have `Model`, `InTokens`, `OutTokens`).
- Produces:
  ```go
  type UsageView struct{ Range string; Ranges []string; U *omlx.Usage; Rows []UsageModelRow; Heat []HeatViewRow; Daily []DailyViewRow; State string; ViaAvailable bool }
  type UsageModelRow struct{ ID string; Requests int; Tokens int64; SharePct int64; Via string } // Via "—" when unknown
  type HeatViewRow struct{ Date string; Cells []HeatCell }; type HeatCell struct{ Hour int; Tokens int64; Bucket int }
  type DailyViewRow struct{ Date string; Requests int; Tokens int64; CachedPct int; BarPct int64 }
  func heatBucket(v, peak int64) int     // 0 when v==0 or peak==0; else 1..4 by v/peak quartile (ceil)
  func usageSince(rng string, now time.Time, loc *time.Location) (string, bool) // today→local midnight; 7d/30d/90d→now-N days; month→1st of month; yesterday→false
  ```
  Route: `GET /admin/engines/usage?engine=ID&range=R`. State: `""` OK, `"off"` (enabled false), `"unavailable"` (available false or 404), `"down"`, `"auth"`.
- [ ] **Step 1: Failing tests:**
  - `TestUsageTabRenders`: totals show `433` and `99%` (from 0.99), leaderboard order by tokens, `Via gateway42` column. A request-log row for the same model (insert via the store with a recent timestamp) shows its token sum.
  - `TestUsageYesterdayNoVia`: `range=yesterday` → the Via column shows `—`.
  - `TestUsageUnknownRange`: `range=1y` → the 7d pill is active, and the fake saw `range=7d`.
  - `TestUsageStates`: enabled false → "Usage statistics are turned off in oMLX". 404 → "Not available on this oMLX version". 401 → "Key rejected".
  - `TestHeatBuckets`: peak 100 → 0→0, 1→1, 25→1, 26→2, 50→2, 75→3, 100→4. `TestHeatBucketsZero`: peak 0 → all 0.
  - `TestUsageSince`: today → local midnight, 7d → now-7d, month → 1st 00:00, yesterday → ok=false.
- [ ] **Step 2: Run** → FAIL.
- [ ] **Step 3: Implement.** The label copy is fixed by the spec: "All traffic to this oMLX server, by model, including requests that did not go through gateway42." and "Via gateway42 counts requests relayed by this gateway; oMLX counts everything it served." Footer: "Kept for {retention_days} days · times in {timezone}". For the store timestamp format, use the one `handleAdminPanel` uses (`time.RFC3339`, UTC).
- [ ] **Step 4: Run** `go test -race ./internal/web/` → PASS.
- [ ] **Step 5:** Leave uncommitted.

### Task 7: Docs, gate, live check

- [ ] **Step 1:** README oMLX section: replace "Model management from the Settings page" with the Models tab, add the Usage tab, and mention the per-model settings (everyday + Advanced).
- [ ] **Step 2:** `gofmt -l .` empty, `go vet ./...`, `golangci-lint run ./...` 0 issues, `go test -race ./...` all ok.
- [ ] **Step 3:** Scratch instance on :7199 against the local oMLX. In light and dark, check: Models list, fit preview, pin/unpin of a model and back, open settings (everyday + Advanced filter) **without saving**, and the Usage tab for 7d and yesterday. Don't load/unload or delete the user's models during the check unless it's reversible (pin/unpin only).
- [ ] **Step 4:** Leave uncommitted. Whole-branch review of the uncommitted diff (`git diff`).
