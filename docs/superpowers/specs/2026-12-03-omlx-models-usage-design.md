# oMLX control plane, phases 2 and 3: Models and Usage tabs: design

Date: 2026-12-03 · Parent: `2026-12-03-omlx-control-plane-design.md` (phases 2 and 3) ·
Builds on phase 1 (branch `feat/omlx-overview`, Engines page with the Overview tab).

## Intent

Continue merging omlx-manager into gateway42 so admins manage oMLX from one place. Phase 2 puts
everything about models on the Engines page: what is on disk, what is loaded, loading with a "will
it fit" check, pin, favourite, hide, per-model settings, delete, and Hugging Face search/download.
Phase 3 shows oMLX's own usage figures (all traffic to the server, by model) next to what went
through gateway42.

## Goals

- Engines page tabs: **Overview · Models · Usage**, each its own address, tab state in the URL.
- Models: every model the server knows, with actions that update the list in place. Load never
  holds a browser request open.
- Per-model settings: everyday settings as proper fields up front, **all other settings behind an
  "Advanced" toggle** (user's choice (c)).
- Usage: totals, per-model leaderboard, hourly heatmap, daily history for a chosen range. oMLX's
  figures are clearly labelled apart from gateway42's.
- Settings page: its model management becomes a link to the Models tab (no two copies).

## Non-goals

- Global server settings, snapshots, reload, sub-keys, clearing stats (phase 4).
- Cost/pricing (omlx-manager has it; gateway42 has no price data).
- Host/service control (phase 5).

## Anti-goals

- A load or download that freezes the page or can be lost by navigating away.
- An Advanced setting changed by accident: nothing is written unless the admin changed it and
  pressed Save.
- oMLX usage figures readable as gateway42's (or the reverse).
- Any action without the CSRF token, or without an admin session.

## Constraints

- Same as phase 1: `internal/omlx`, `engine.OMLXJSON`, admin session + `requirePasswordChanged`
  on pages, 401 JSON on fragment/JSON routes, CSRF via `ws.CSRF` (form field `_csrf` or header
  `X-CSRF-Token`), no inline `style=` in templates, Org42 tokens, light and dark themes.
- oMLX 0.7.x/0.8.x API (verified live on 0.8.4 on 2026-12-03):
  - `GET /v1/models/status`: all models: `loaded`, `is_loading`, `loading_started_at`,
    `estimated_size`, `pinned`, `is_favorite`, `is_hidden`, `is_helper`, `model_type`,
    `model_context_length`, `max_context_window`, `last_access`, plus `final_ceiling`,
    `current_model_memory`, `load_seconds_per_gb_estimate`.
  - `POST /v1/models/{id}/load` and `/unload` (as Settings uses today; load can take minutes).
  - `PUT /admin/api/models/{id}/settings` with a partial object writes those keys. With `{}` it
    returns `{"settings": {...}}` unchanged, which is how settings are read.
    `POST /admin/api/models/{id}/settings/reset` restores defaults. Pin/favourite/hide are the
    settings keys `is_pinned`, `is_favorite`, `is_hidden`.
  - `DELETE /admin/api/hf/models/{id}`, `GET /admin/api/hf/search`, `POST /admin/api/hf/download`,
    `GET /admin/api/hf/tasks` (already used by Settings).
  - `GET /admin/api/usage?range=R&include_details=true` (`include_details` must be a real boolean).
    R ∈ `today, yesterday, 7d, 30d, 90d, month`. Answer: `enabled`, `available`, `retention_days`,
    `start`, `end`, `timezone`, `totals`, `models[]` (`model_id` + totals shape), `heatmap[]`
    (`date`, 24 `tokens`), `daily[]` (`date` + totals shape), `hourly[]`. In this endpoint
    `cache_efficiency` is a **0-1 fraction** (unlike `/api/status`).

## Approaches considered

| | Approach | Trade-off | Verdict |
|---|---|---|---|
| A | Separate server-rendered page per tab. Actions are small fetch POSTs with the CSRF token that re-fetch the model list fragment. Load is fired asynchronously and shown via oMLX's `is_loading` | A bit more JS than Settings. Fast, bookmarkable, load never blocks | **Chosen** |
| B | Plain form posts with redirect, like Settings today | Least code, works without JS. Every click reloads the page, and Load holds the request up to 10 min | Rejected |
| C | One page, JS-switched tabs | Instant tab switch. Loads data you didn't ask for, no per-tab links, unlike the rest of the console | Rejected |

## Phase 2: Models tab

### What the admin sees

```
Overview  [Models]  Usage                       oMLX · studio ▾
Memory 41.5 / 120.9 GB (34%) · load speed ≈ 2.1 s/GB
[ Search Hugging Face… ]                                   Show hidden (2)
 ●  Inkling-2-Mini-…-mtp   19.0 GB  128k  pinned ★    used 33m   Unload  Settings  ⋯
 ●  gemma-4-e2b-it-4bit     4.3 GB   32k  pinned      used 3h    Unload  Settings  ⋯
 ○  qwen3-32b-4bit         18.1 GB   40k              used 2d    Load    Settings  ⋯
 ◐  llama-3-8b              4.5 GB        loading… 12s
```

- **List:** all models from `/v1/models/status`, favourites first, then loaded, then by name.
  Columns: state dot (loaded / loading / not loaded), id, size (`estimated_size`), context
  (`max_context_window` or `model_context_length`), flags (pinned, favourite ★, helper),
  last used (`last_access`, as "used 3h"), actions. Hidden models are left out unless "Show
  hidden (N)" is on (kept in the URL as `&hidden=1`).
- **Row actions:** Load / Unload · Settings · a "⋯" menu with Pin/Unpin, Favourite/Unfavourite,
  Hide/Unhide, Delete. Delete asks for confirmation in place ("Delete weights? Confirm / Cancel"),
  not with a browser `confirm()`.
- **Load with fit check:** pressing Load on a model shows an inline preview first: "Needs ≈ X GB,
  free Y GB of Z GB, ≈ N s to load". When X > free it warns "oMLX may unload idle, unpinned models
  to make room". Pressing Confirm sends the load. Free = ceiling − current model memory. Time =
  `load_seconds_per_gb_estimate` × GB, shown only when oMLX gives an estimate.
- **Async load:** the server starts the oMLX load in a background goroutine (10 min timeout, as
  today) and answers 202 at once. The list polls every 2s while any model is loading. A failed load
  is kept in memory per engine+model and shown on that row ("Load failed: …", dismissible) until
  dismissed or the next load.
- **Unload, pin, favourite, hide, delete** are synchronous calls (short timeout), then the list
  refreshes. Errors show as a flash line above the list.
- **Hugging Face:** the search box and the download progress move here from Settings, reusing the
  existing handlers (`/admin/omlx-search`, `/admin/omlx-download-stream`) and their JS, scoped to
  the selected engine. A finished download refreshes the list.
- **Settings page:** the per-engine model list and HF search on Settings are replaced by "Manage
  models on the Engines page →" linking to `/admin/engines/models?engine={id}`. The
  `/admin/omlx-model-action` POST stays for compatibility but nothing links to it.

### Per-model settings

Opened from Settings on a row, as an inline panel under the row (no modal).

- **Everyday** (always shown, typed inputs; empty = oMLX default):
  temperature (0–2, step 0.05), top_p (0–1, step 0.01), top_k (integer ≥ 0),
  repetition_penalty (0.5–2, step 0.01), max_tokens (integer ≥ 1), max_context_window
  (integer ≥ 1), and a "Default model" switch (`is_default`).
- **Advanced** (toggle, closed by default): every other key oMLX returned, sorted, with a filter
  box. The input type follows the current value's JSON type: boolean → switch, number → number
  box, string → text box, null → text box (empty), other (array/object) → read-only JSON.
  Labels are the raw key names (`turboquant_kv_bits`). Pin/favourite/hide keys are excluded,
  because the row actions own them.
- **Save** sends only the keys whose value changed (a diff against what was loaded), as one PUT.
  Number fields are sent as numbers, and an emptied everyday field is sent as `null`. **Reset to
  defaults** asks for confirmation in place, then POSTs reset. Both refresh the panel and the list.
- Validation happens in the browser (min/max/step) and again on the server for the everyday keys.
  Advanced keys are passed through as typed.

### Routes (phase 2)

| Route | Answer |
|---|---|
| `GET /admin/engines/models?engine=ID[&hidden=1]` | page (tab) |
| `GET /admin/engines/{id}/models[?hidden=1]` | list fragment |
| `POST /admin/engines/{id}/models/action` form `model`, `action` ∈ load, unload, pin, unpin, favorite, unfavorite, hide, unhide, delete, dismiss | JSON `{ok, message}`. Load → 202 |
| `GET /admin/engines/{id}/models/settings?model=M` | settings panel fragment |
| `POST /admin/engines/{id}/models/settings` form `model` + `changes` (JSON object) | JSON `{ok, message}` |
| `POST /admin/engines/{id}/models/settings/reset` form `model` | JSON `{ok, message}` |

All POSTs go through `ws.CSRF` and need an admin session. Every POST writes one system-log line:
`slog.Info("omlx admin action", "engine", id, "action", a, "model", m, "ok", bool)`.

## Phase 3: Usage tab

```
Overview  Models  [Usage]          today · yesterday · [7d] · 30d · 90d · month
All traffic to this oMLX server, by model, including requests that did not go through gateway42.
REQUESTS 433   TOKENS 74.6M (74.5M in · 88K out)   CACHED 99%   GEN 53 tok/s   PREFILL 266 tok/s   AVG 10.0 s
Model                         Requests  Tokens   Share        Via gateway42
Inkling-2-Mini-…-mtp            420     74.6M   ██████████    12.1M
gemma-4-e2b-it-4bit              13     10.2K   ▏              —
Hourly tokens   (7 rows × 24 cells, shade by quantile)
Daily           (one row per day: requests, tokens, bar)
Kept for 30 days · times in Europe/Amsterdam
```

- **Range** pills, default `7d`, kept in the URL (`&range=7d`). An unknown value falls back to 7d.
- **Totals:** requests, total tokens (in · out), cached % (fraction × 100), generation and prefill
  tok/s, average request seconds.
- **Leaderboard:** per-model requests, tokens, share of the range's tokens (as a `<progress>`),
  and **Via gateway42**: tokens from gateway42's own request log for the same model and window,
  summed over clients (`store.UsageByClient(since)`, grouped by model). This column is shown for
  today, 7d, 30d, 90d and month (each has a "since"), and as "—" for yesterday (the store has no
  end bound). Header note: "Via gateway42 counts requests relayed by this gateway; oMLX counts
  everything it served."
- **Heatmap:** rows from `heatmap[]` (date × 24 hours), each cell shaded in 5 buckets by its share
  of the range's peak hour (classes `.hm-0`…`.hm-4`, no inline styles), title text with the exact
  count.
- **Daily:** a table, one row per `daily[]` entry: date, requests, tokens, cached %, with a
  `<progress>` of tokens against the busiest day.
- **States:** `enabled:false` → "Usage statistics are turned off in oMLX". `available:false` or a
  404 → "Not available on this oMLX version". An engine that is down or rejects the key → the same
  wording as Overview.
- Not cached (read on demand, 5s timeout). No auto-refresh.

### Routes (phase 3)

| Route | Answer |
|---|---|
| `GET /admin/engines/usage?engine=ID&range=R` | page (tab) |

## Shared

- The tabs are links (`/admin/engines?engine=ID`, `/admin/engines/models?engine=ID`,
  `/admin/engines/usage?engine=ID`), and the engine tabs keep the current tab. The sidebar's
  "Engines" item stays active on all three.
- The engine picker and the "no oMLX engine" empty state are shared with Overview.
- New types in `internal/omlx`: `Usage`, `UsageTotals`, `UsageModel`, `HeatRow`, `DailyRow`
  (copied from omlx-manager, plus `enabled`), and the full `ModelsStatus` (already there). Fetch
  helpers: `Models(ctx, a)`, `ModelAction(ctx, a, action, id)`, `ModelSettings(ctx, a, id)`,
  `SaveModelSettings(ctx, a, id, changes)`, `ResetModelSettings(ctx, a, id)`,
  `GetUsage(ctx, a, range)`.
- After any successful model action, invalidate that engine's Overview cache entry so Overview
  and the dashboard tile reflect it at once.

## Testing

- `internal/omlx`: every fetch helper against an `httptest` fake (paths, methods, bodies,
  `include_details=true`, a 0-1 `cache_efficiency` kept as a fraction, a settings diff sent as
  partial JSON).
- Web: Models list ordering and hidden toggle; each action posts the right oMLX call and needs
  CSRF and a session; load returns 202 at once while oMLX hangs, and a failed async load shows on
  the row; settings fragment splits everyday/advanced and excludes pin/fav/hide; save sends only
  changed keys with types; reset; the Settings page links to Models; Usage renders totals,
  leaderboard with "Via gateway42", heatmap buckets, the yesterday "—" case, and
  disabled/unavailable states; unknown range falls back to 7d.
- Live check against the local oMLX (port not 7100), light and dark.

## Calls made without asking (check these)

- Delete and Reset confirm **in place** (two-step button), not with the browser's `confirm()`.
  Settings uses `confirm()` today.
- The load preview warns but does not block when the model won't fit, because oMLX evicts idle
  unpinned models itself.
- Failed async loads are kept in memory only, so they're lost on restart.
- "Via gateway42" uses the request log's served model name, which can differ from oMLX's model id
  if a client used an alias. Unmatched gateway rows are not shown.
- Usage has no auto-refresh and no cache. Models polls only while something is loading.
- `/admin/omlx-model-action` stays but is unlinked. It's removed in phase 4 cleanup.

## Left to the builder

Markup and CSS within the Org42 tokens. Exact timeouts other than load (10 min). How the HF JS is
shared between Settings (removed) and Models (moved). Whether the settings panel's diff happens in
JS (preferred) or server-side.
