# oMLX control plane in gateway42: design

Date: 2026-12-03 · Status: approved approach, phase 1 specified in detail

## Intent

Bring omlx-manager (org42-consulting/oxml-manager, a terminal UI for oMLX) into gateway42 so that
admins have **one control plane** for everything: clients, keys, quotas, and also the oMLX servers
behind the gateway. Admins should not need oMLX's own `/admin` page or omlx-manager any more. The
first thing to deliver, and what the new page leads with, is **live load and memory**.

## Goals

- A new **Engines** page in the console's sidebar, which grows over four phases into tabs:
  Overview · Models · Usage · Config.
- Every figure comes from the running oMLX server (its own APIs). No mock data and no extra agent on
  the oMLX host.
- A load/memory KPI tile on the dashboard that links to the Engines page.

## Non-goals

- Not covered: chat (gateway42 clients already chat through the API).
- launchd service control, the oMLX log tail and host CPU/GPU/disk readings are **not in phases
  1–4** but are in scope as **phase 5**. gateway42 always runs on the same Mac as oMLX (user,
  2026-12-03), so these can be read locally.
- No new alerting or notification system in this work.

## Anti-goals (a failure even if it technically works)

- An admin has to open a second UI or log in again (so embedding oMLX's `/admin` in a frame is
  ruled out).
- The oMLX admin API key reaches the browser.
- A slow or down oMLX engine slows down or breaks the dashboard or the rest of the console.
- oMLX's per-model token figures look like gateway42's per-client figures, so admins confuse the
  two.

## Constraints

- Go, existing structure: `internal/engine` (registry, `OMLXJSON`/`OMLXRequest`, `IsOMLX`,
  `Registry.OMLXEngine(id)`), `internal/web` (handlers, `server.go` routes), `templates/` with
  `base.html` sidebar, Org42 dark design tokens (`docs/design/org42-dark.md`), light theme
  supported.
- Admin routes sit behind the existing session auth and CSRF (`internal/web/csrf.go`). New
  POSTs in later phases must use the same CSRF token.
- Several engines may be configured, of types oMLX, OpenAI-compatible and Ollama. Only oMLX
  engines get the rich view.
- oMLX version targeted: 0.7.x. Payload shapes are taken from omlx-manager's `client/types.go`,
  which were captured from live oMLX 0.7.3.

## Approaches considered

| | Approach | Trade-off | Verdict |
|---|---|---|---|
| A | Native gateway42 pages. Go handlers call oMLX via `OMLXJSON` and return JSON, and the page polls | Most work. One look, one login, key stays server-side, actions can be logged | **Chosen** |
| B | Import omlx-manager's `client` package as a Go module | Free tested types. But it ties gateway42 to a TUI's release cycle, and its own HTTP client bypasses the engine registry | Folded into A: **copy the response types** into a new `internal/omlx` package, don't import the module |
| C | Embed oMLX's `/admin` dashboard in a frame | Cheap. But a second look and a second login, no gateway-side logging | Rejected (anti-goal) |

The user picked A with the types copied in.

## Phases (each ships on its own)

1. **Live overview** (this doc, detailed below)
2. **Models**: load/unload with a "will it fit" preview (size against live ceiling, plus
   `load_seconds_per_gb_estimate`), pin, favourite, hide, per-model settings
   (`/admin/api/models/{id}/settings`, `/settings/reset`), and the existing HF search/download/delete
   moved here from Settings.
3. **Usage from oMLX**: `/admin/api/usage?range=…&include_details=true`: per-model leaderboard,
   24-hour heatmap, daily history. Shown next to gateway42's per-client usage, each clearly titled
   ("All traffic to this oMLX server, by model" vs "Traffic through gateway42, by client").
4. **Server config**: `/admin/api/global-settings` editor, snapshots and restore (gateway42 stores
   the snapshots in its DB), `/admin/api/reload`, sub-keys (`/admin/api/sub-keys`),
   `/admin/api/stats/clear`.

5. **Host and service** (gateway42 runs on the oMLX Mac): host CPU/GPU/memory/disk readings
   (`top`, `vm_stat`, `ioreg`, as omlx-manager's `sysmon` does), launchd start/stop/restart of the
   oMLX service, and a filtered tail of the oMLX server log. To be brainstormed separately.

For phases 2 to 5: every state-changing action is written to the system log (`slog`, visible under
Logs → System) with admin, engine, action and target. gateway42 has no separate admin-action audit
log today. Adding one is out of scope.

## Phase 1: Live overview (detailed)

### What the admin sees

```
┌ oMLX · studio-01  [studio-02]                  Auto-refresh: 5s ▾ ┐
│ ● Running v0.7.3 · up 3d 4h                                        │
│ ACTIVE 2   WAITING 0   GEN 41 tok/s   PREFILL 820 tok/s   CACHE 63% │
│ Memory  ████████████░░░░░░  38.2 / 54.0 GB   soft▲   hard▲  normal  │
│ Loaded models                                                      │
│  qwen3-32b-4bit   18.1 GB  📌  generating 1 · prefilling 1         │
│  gemma-3-12b       7.4 GB      idle 4m                             │
│ M3 Ultra · 64 GB · 60 GPU cores    Checks: /health ✓ 4ms  /api ✓ … │
└────────────────────────────────────────────────────────────────────┘
```

- **Page:** `GET /admin/engines`, sidebar entry "Engines" between Dashboard and Settings, with the
  Overview tab active. The Models/Usage/Config tabs are not shown until their phase ships.
- **Engine tabs:** one per oMLX engine, by engine name, first one selected. Selection is kept in the
  URL (`?engine={id}`) so a reload or a shared link keeps it. Non-oMLX engines are listed in a small
  "Other engines" strip below (name, type, up/down, the same data as today's status card) and get
  no tab.
- **Headline:** status dot plus plain words ("Running", "Not answering", "Key rejected"), version,
  uptime.
- **Load row:** active requests, waiting requests, avg generation tok/s, avg prefill tok/s, cache
  hit rate.
- **Memory:** a bar of model memory used against the ceiling, with markers at the soft and hard
  pressure thresholds when pressure is enabled, and the pressure level as text. The bar turns
  amber past soft and red past hard.
- **Loaded models:** id, resident size, pinned marker, and either "generating N · prefilling M ·
  waiting K" or "idle Xm". Models currently loading show "loading… Ns". Unloaded models are not
  listed here (that's phase 2).
- **Device and checks:** chip, RAM, GPU cores. Endpoint checks for `/health` (no key),
  `/v1/models`, `/api/status`, `/admin/api/activity`: each OK/failing, with latency.
- **Refresh:** the same Off/5s/10s/30s/60s selector as the dashboard's engine card, default 5s on
  this page. Only the selected engine is polled.

### Data sources (oMLX 0.7.x)

| UI element | Endpoint | Fields |
|---|---|---|
| Headline, load row | `GET /api/status` | `version`, `uptime_seconds`, `active_requests`, `waiting_requests`, `avg_generation_tps`, `avg_prefill_tps`, `cache_efficiency` (**already a percent, 0-100**), `model_memory_used/max` |
| Memory bar, per-model activity | `GET /admin/api/activity` | `active_models.models[]` (`id`, `active_requests`, `waiting_requests`, `idle_seconds`, `prefilling[]`, `generating[]`), `memory_pressure` (`enabled`, `current_bytes`, `soft_bytes`, `hard_bytes`, `pressure_level`), `model_memory_used/max` |
| Sizes, pinned, loading | `GET /v1/models/status` | `final_ceiling`, `models[]` (`loaded`, `is_loading`, `loading_started_at`, `resident_estimated_size`, `actual_size`, `pinned`) |
| Device | `GET /admin/api/device-info` | `chip_name`, `chip_variant`, `memory_gb`, `gpu_cores` |
| Liveness | `GET /health` (no key) | `status` |

The memory ceiling shown is `final_ceiling` from `/v1/models/status` when present, otherwise
`model_memory_max`.

### Server side

- **New package `internal/omlx`:** response types copied from omlx-manager `client/types.go`
  (Health, RuntimeStatus, ModelsStatus/ModelStatus, DeviceInfo, Activity*, MemoryPressure) with a
  header comment naming the source and the oMLX version. Fetch functions take an
  `*engine.OpenAICompatAdapter` and use `engine.OMLXJSON`, so auth and base URL come from the
  registry as they do today. `engine.OMLXModelStatus` and `OMLXModelStatuses` move to, or are
  replaced by, this package.
- **`Snapshot(ctx, adapter) Overview`:** calls the four endpoints **concurrently**, each with its
  own timeout (builder's call, about 2s), and returns one view struct. A failed endpoint fills an
  `Errors map[string]string` and leaves its section empty. It never fails the whole snapshot.
  Endpoint checks are timed from these same calls plus `/health` and `/v1/models`, so there are no
  duplicate requests.
- **`GET /admin/engines`:** server-renders the page shell, the engine tabs and the first snapshot,
  so the page is useful without JS.
- **`GET /admin/engines/{id}/overview.json`:** returns the snapshot as JSON for polling. 404 if the
  id isn't an oMLX engine. Admin session required, as on all `/admin/*` routes.
- **Caching:** snapshots are cached per engine for 2s, so several open tabs or admins don't
  multiply load on oMLX.

### Dashboard KPI tile

- A fifth tile in `kpi-grid`, "oMLX memory": combined used / ceiling across oMLX engines as GB
  and percent, with a note "N active · M waiting". The tile is `is-alert` when any engine is past
  soft pressure or not answering. The whole tile links to `/admin/engines`.
- Filled from the same cached snapshots, with a short overall budget (about 1.5s) at dashboard render.
  When over budget or with no oMLX engine, it shows "—" and the note "No oMLX engine" or "Not
  answering", and the dashboard still renders.

### Errors and states

- No oMLX engine configured: the page shows an empty state linking to Settings → Engines, and
  mentions that an OpenAI-compatible engine that is really oMLX needs its type changed (reuse
  `Registry.NoOMLXEngineError` wording).
- Engine down: the headline says "Not answering", the other sections are dimmed with their last
  values and a "last updated Xs ago" note. Polling continues.
- 401/403 from oMLX: the headline says "Key rejected — check the engine's API key in Settings".
- An admin-only endpoint missing (older oMLX): that section reads "Not available on this oMLX
  version". The rest works.

### Testing

- Unit tests in `internal/omlx` against an `httptest` server serving recorded 0.7.3 payloads:
  decoding, the percent-vs-fraction cache field, partial failure (one endpoint 500 or slow), ceiling
  fallback.
- Web tests: `/admin/engines` renders tabs for oMLX engines only. `overview.json` requires a
  session and 404s for non-oMLX ids. The dashboard tile renders "—" when the engine times out, and
  the dashboard still returns 200 within budget.
- Manual check against a live oMLX on a throwaway port (not 7100) in light and dark themes.

## Calls made without asking (check these)

- The dashboard's existing "Inference Engine Status" card **stays unchanged** in phase 1. It
  covers every engine type, and the new tile is only for oMLX.
- The tok/s and cache figures from `/api/status` are averages since the server started, not
  readings for the current moment. They are labelled "avg since start" so the load row doesn't look
  more live than it is. Live load is the active/waiting counts and the per-model activity.
- The Engines page defaults to a 5s refresh. The dashboard card keeps its 10s.
- Snapshots are cached for 2s per engine to protect oMLX from many open tabs.

## Left to the builder

- Exact timeouts and cache TTL (values above are guidance).
- Markup and CSS for the memory bar and tabs, within the Org42 dark tokens.
- Whether `Snapshot` lives in `internal/omlx` or `internal/web` (prefer `internal/omlx`).
- How the existing `engine.OMLXModelStatus` callers move over to the new types.
