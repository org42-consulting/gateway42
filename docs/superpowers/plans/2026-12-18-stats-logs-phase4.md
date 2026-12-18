# Statistics and logs (phase 4) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A Usage page that shows the traffic through gateway42 over today, 24 hours, 7 days or 30
days, per client, model and engine, with a CSV export. One Logs page holds every log: requests,
gateway, and each engine's log.

**Architecture:** The Usage page reads `request_logs` through one hourly aggregate query per page
view (one row per UTC hour, client, model and engine). Totals, the comparison, the heatmap,
leaderboards, outcomes and the CSV are built from those rows in Go. Speed comes from a second
query, and refusals by the rate limit from a small new table. The Logs page is a single card with a
source selector. Requests and the gateway log keep their JSON endpoints, which gain levels and the
words/`-word` search. An engine source loads the fragment the engine page already serves.

**Tech Stack:** Go, `html/template`, SQLite (`internal/store`, reader pool for every aggregate),
gorilla/mux. No new dependencies and no front-end libraries.

**Spec:** `docs/superpowers/specs/2026-12-17-omlx-manager-into-gateway42-design.md` (sections
"Phase 4: statistics and logs", "Anti-goals", "Constraints", "Testing").

## What the code settles

Read on 2026-12-18 in gateway42 `main` (4f4d97f).

1. **A request refused by the rate limit never reaches the request log.** The middleware order is
   Auth, RateLimit, CSRF, RequestLog (`main.go`, `middlewareChain`), so the 429 is written before a
   log row exists. Quota refusals happen inside the handlers and are logged as 429.
2. **An engine's own failure always sets `upstream_error`**, including an engine 429
   (`engineFailure` plus `SetUpstreamErr` at every call site). A logged 429 with an empty
   `upstream_error` is therefore a quota refusal. 401s never reach the log (Auth runs first).
3. **`ts` is `time.Now().UTC().Format(time.RFC3339)`**: fixed width, so `substr(ts,1,13)` is the
   UTC hour and text comparison is chronological (`idx_request_logs_ts` serves every range).
4. **The request search** uses FTS5 with the trigram tokenizer over `path, client_ip, user_name,
   model_served, engine_name`, as one phrase (`ftsPhrase`). Trigram cannot match a term shorter than
   3 characters, and `request_id` is not indexed. So the hint "search the id on the Logs page"
   (`RequestLog` middleware) finds nothing today.
5. **The engine log view is complete already** (`handleServiceLog`, `service-log` template): levels,
   words/`-word` filter (`host.FilterLog`), Repeated problems, status checks left out, keys masked,
   Follow, Download.
6. **The dashboard counts a failed request as "unreported"**: `UsageByClient` counts any zero-token
   row on a chat path, including 502s.

## Calls made in this plan (check these)

- **Refusals by the rate limit are counted, not logged**: per client per hour in a new table
  `rate_limited`, held in memory and written every 5 s. Logging each refused request would let one
  runaway client add a row per refusal (millions a day). The other way: move `RequestLog` in front
  of `RateLimit` so each refusal is a row on the Logs page too.
- **"Requests" counts model work only**: chat completions, messages, completions, responses,
  embeddings, images, audio and moderations. `/v1/models`, `/v1/whoami`, token counting and MCP
  calls are left out, as the dashboard already leaves out the first three.
- **"Unreported"** is a request that was answered (status below 400) on a path that carries token
  counts, with none. The dashboard's panel changes to the same rule, so the two pages agree.
- **The change** compares the same span one period earlier (today until now against yesterday until
  the same time). It is shown only when the log reaches back to the start of that earlier span, so
  30 days, a fresh box or a reset log show no change instead of a guess.
- **7 days and 30 days are local calendar days including today**, as phase 3's renders are.
- **Speed is per model**, since an average across models moves whenever someone switches model (the
  phase 2 lesson). p95 is shown from 20 requests up.
- **The heatmap measures tokens**, or requests when the selection has none (an image engine).
- **The CSV has one row per local day, client, model and engine**: enough to rebuild every total,
  leaderboard and outcome on the page.
- **Sidebar order**: Dashboard, Clients, Engines, **Usage**, System, Settings, Logs, Help.
- **The engine page keeps a 20-entry tail** (info and above) with Follow, Download and a link to the
  Logs page. The filter and Repeated problems move to the Logs page.
- **Logs**: 25 rows a page; Follow refreshes every 3 s and turns off on a page past the first.

## Global Constraints

- The page is labelled "Traffic through gateway42", so it is not confused with oMLX's own
  per-model history on the engine's Usage tab.
- Filters: today, 24 h, 7 d, 30 d; client; model; engine.
- Unreported usage is counted as unreported, "never folded into zero". A figure the log cannot give
  reads "—" or "not available", never 0 or a guess.
- "Days run from local midnight on the box. The quota stays a UTC day as today, and the quota panel
  says so."
- The request log is pruned after 30 days (`GW42_LOG_RETENTION_DAYS`), so 30 days is the longest
  range. Refusal counts follow the same retention.
- Aggregates run on the reader pool (`s.r`). The Usage page reads only the database: it never waits
  on an engine.
- Logs: "text search (words ANDed, `-word` excludes)", level filter, follow, "repeated problems" for
  the engine logs. Engine logs stay masked (`host.MaskSecrets`).
- Server-rendered `html/template`; no `style` attributes in templates (`TestTemplatesHaveNoInlineStyles`);
  assets offline; pages in English.
- Admin pages redirect a non-admin to `/`; JSON endpoints answer 401; every POST keeps CSRF.
- The installer contract (`/admin/engines/manage`, `/admin/engines/add`, `/admin/engine-settings`)
  is untouched.
- Test against fakes only: no real `brew`, `launchctl` or `plutil`, and ports 4200, 8000 and 8420
  are never contacted.

## Review Focus

- **A model or client name that a spreadsheet runs as a formula.** `model_requested` is whatever an
  API caller sent, so `=HYPERLINK(…)` or `+cmd` can reach the CSV. Every cell starting with `=`,
  `+`, `-`, `@`, a tab or a carriage return gets a leading `'`. Test in Task 4:
  `TestUsageCSVDefusesFormulas`.
- **A day with a clock change.** In Europe/Amsterdam, 2026-10-25 has 25 hours and 2026-03-29 has
  23. Days still start at local midnight, 7 d is still 7 rows, the doubled hour is summed and the
  missing hour reads as outside. Tests in Task 3: `TestUsageSpanAcrossDST`,
  `TestHeatmapOnA25HourDay`.
- **A comparison with nothing before it**: a box installed three days ago, a log reset, or 30 d,
  whose earlier span is past retention. No change is shown; never "+∞%" or "−100%". Test in
  Task 3: `TestChangeNeedsAFullPreviousPeriod`.
- **A search typed as anything**: one or two characters, quotes, `%`, `_`, FTS words (`OR`, `NEAR`,
  `*`), a lone `-`. Each is literal text, and none gives an error or a SQL/FTS failure. Test in
  Task 5: `TestRequestSearchTakesAnyTextLiterally`.
- **A client hammering at its rate limit.** Thousands of refusals a second never block a request.
  Each flush writes at most one row per client per hour. Test in Task 2:
  `TestRateLimitFloodWritesOneRowPerHour`.

---

## File map

| File | Responsibility |
|---|---|
| `internal/store/usage.go` (new) | `UsagePaths`, `TokenPaths`, `UsageHours`, `SpeedSamples`, `OldestRequestLog` |
| `internal/store/ratelimited.go` (new) | `rate_limited` table: count, flush, read, prune, reset |
| `internal/store/requestsearch.go` (new) | `RequestLogsFind`: words, exclusions, request ids, levels |
| `internal/store/db.go`, `logwriter.go` | Schema, `UsageByClient` rule, prune and reset, flush loop |
| `internal/api/middleware.go`, `audit.go` | The rate limit counts what it refuses |
| `internal/host/logtail.go` | `Terms`, shared by every log search |
| `internal/web/usage_page.go` (new) | Filter, spans, the page's figures (pure, no I/O) |
| `internal/web/usage_handlers.go` (new) | `/admin/usage`, `/admin/usage.csv` |
| `internal/web/logs_page.go` (new) | Sources, gateway-log filter, the two JSON endpoints |
| `internal/web/handlers.go`, `pages.go`, `server.go`, `quota_panel.go`, `engines_service.go` | Wiring |
| `templates/usage.html` (new), `logs.html`, `base.html`, `dashboard.html`, `engines.html`, `help.html` | Pages |
| `static/gateway42.css` | Heatmap steps, tiles, the Logs card |
| `README.md`, the spec | As built |

---

### Task 1: Usage queries

**Files:**
- Create: `internal/store/usage.go`, `internal/store/usage_test.go`
- Modify: `internal/store/db.go` (`UsageByClient`), `internal/store/store_test.go`
- Test: `internal/store/usage_test.go`, `internal/store/store_test.go`

**Interfaces:**
- Produces:

```go
var UsagePaths = []string{"/v1/chat/completions", "/v1/messages", "/v1/completions", "/v1/responses",
	"/v1/embeddings", "/v1/images/generations", "/v1/audio/speech", "/v1/audio/transcriptions",
	"/v1/audio/translations", "/v1/moderations"}
var TokenPaths = []string{"/v1/chat/completions", "/v1/messages", "/v1/completions", "/v1/responses", "/v1/embeddings"}
var ChatPaths = []string{"/v1/chat/completions", "/v1/messages", "/v1/completions", "/v1/responses"}
const RenderPath = "/v1/images/generations"

// UsageHour is one UTC hour of traffic for one client, model and engine.
type UsageHour struct {
	Hour                  time.Time // UTC, start of the hour
	Client, Model, Engine string    // Model: served, else requested, else "(unknown)"
	Requests, Renders     int
	InTokens, OutTokens   int64
	Unreported            int // status < 400 on a TokenPath, both counts 0
	Completed, CutShort, Failed, RefusedQuota, Rejected int
}
type UsageScope struct{ Client, Model, Engine string } // "" is every one
type SpeedSample struct {
	Model                         string
	TTFTMs, DurationMs, OutTokens int
	Streamed                      bool
}
func (s *Store) UsageHours(from, to time.Time) ([]UsageHour, error)                      // [from, to), UsagePaths only
func (s *Store) SpeedSamples(from, to time.Time, scope UsageScope) ([]SpeedSample, error) // completed ChatPaths rows
func (s *Store) OldestRequestLog() (time.Time, bool, error)                              // false: the log is empty
```
- Each row falls into exactly one outcome, the first rule that matches: **Failed**
  `upstream_error <> '' OR status_code >= 500`; **RefusedQuota** `status_code = 429`; **Rejected**
  `status_code >= 400`; **CutShort** `outcome <> ''`; else **Completed**. SpeedSamples takes only
  Completed rows on `ChatPaths`.
- `UsageByClient`'s unreported count gains `AND status_code < 400`.

- [ ] **Step 1: Write the failing tests** (rows inserted straight into a temp store, as
  `store_test.go` does):
  - `TestUsageHoursClassifiesOutcomes` (table): 200 → Completed; 200 with outcome
    "client disconnected" → CutShort; 502 with an upstream error → Failed; 400 with an upstream
    error → Failed; 429 without one → RefusedQuota; 429 with one → Failed; 404 without one →
    Rejected; 500 with none → Failed. The six counts always add up to `Requests`.
  - `TestUsageHoursBucketsByUTCHourAndKey`: rows at 09:05Z and 09:55Z of one client, model and
    engine give one row with `Hour` 09:00Z; another engine gives a second row; a row at exactly `to`
    is left out and one at `from` is kept.
  - `TestUsageHoursCountsOnlyModelWork`: `/v1/models`, `/v1/whoami`, `/v1/messages/count_tokens`
    and `/v1/mcp/execute` rows are absent; a `/v1/images/generations` row counts in `Requests` and
    `Renders`.
  - `TestUsageHoursUnreported`: a 200 on `/v1/chat/completions` with 0/0 counts; a 502 with 0/0
    does not; a 200 render with 0/0 does not (renders carry no tokens).
  - `TestUsageHoursModelFallback`: served, else requested, else `(unknown)`.
  - `TestSpeedSamplesScope`: only Completed `ChatPaths` rows; each `UsageScope` field narrows them;
    `Model` matches the same fallback expression.
  - `TestOldestRequestLog`: an empty log gives false; else the earliest `ts`.
  - Change `TestUsageByClient` (`store_test.go`) so a zero-token 502 is no longer unreported. Keep
    `legacy-bot`'s zero-token 200 as 1.
- [ ] **Step 2:** `go test ./internal/store -run 'UsageHours|SpeedSamples|OldestRequestLog|UsageByClient'`.
  Expected: FAIL, undefined `UsageHours`, `SpeedSamples`, `OldestRequestLog`.
- [ ] **Step 3:** Implement in `usage.go`. UsageHours is one `GROUP BY substr(ts,1,13), user_name,
  model, engine_name` over `ts >= ? AND ts < ? AND path IN (…)`, with the outcome rule as `SUM(CASE
  …)` columns. Parse the hour with `time.Parse("2006-01-02T15", h)`. Build the `IN` lists from the
  slices, never from input.
- [ ] **Step 4:** Same command. Expected: PASS. Then `go test ./internal/store ./internal/web`.
  Expected: PASS.
- [ ] **Step 5:** Commit `feat(store): hourly usage, speed samples, and one rule for unreported`.

### Task 2: Counting refusals by the rate limit

**Files:**
- Create: `internal/store/ratelimited.go`, `internal/store/ratelimited_test.go`
- Modify: `internal/store/db.go` (schema, `PruneLogs`, `ResetSystem`),
  `internal/store/logwriter.go` (`StartLogWriters`), `internal/api/audit.go`,
  `internal/api/middleware.go` (`RateLimit`), `internal/api/helpers_test.go` (`auditCapture`)
- Test: `internal/store/ratelimited_test.go`, `internal/api/middleware_test.go` (or the file that
  tests `RateLimit`), `internal/api/usage_paths_test.go` (new)

**Interfaces:**
- Consumes: `store.UsagePaths` (Task 1).
- Produces:

```go
// rate_limited(hour TEXT NOT NULL, user_name TEXT NOT NULL, n INTEGER NOT NULL, PRIMARY KEY(hour, user_name))
func (s *Store) CountRateLimited(client string, at time.Time) // memory only, never blocks on the database
func (s *Store) FlushRateLimited() error                    // one transaction; n = n + excluded.n
type RefusalHour struct {
	Hour   time.Time // UTC
	Client string
	N      int
}
func (s *Store) RateLimitedHours(from, to time.Time) ([]RefusalHour, error)
```
- `api.AuditLogger` gains `CountRateLimited(client string, at time.Time)`. `RateLimit` calls it with
  `user.Name` and `time.Now()` beside `metrics.RateLimited.Inc()`.
- `StartLogWriters` also starts a loop that calls `FlushRateLimited` every 5 s. Its `waitDone`
  includes the last flush after cancel. `PruneLogs` deletes hours before the cutoff. `ResetSystem`
  deletes the table and clears the counts held in memory.

- [ ] **Step 1: Write the failing tests:**
  - `TestRateLimitedCountsPerClientPerHour`: counts for "a" at 09:10Z, 09:50Z and 10:01Z and for
    "b" at 09:30Z; after a flush, `RateLimitedHours(08:00Z, 11:00Z)` gives exactly a@09:00Z = 2,
    a@10:00Z = 1, b@09:00Z = 1; `RateLimitedHours(10:00Z, 11:00Z)` gives a@10:00Z = 1 only.
  - `TestRateLimitFloodWritesOneRowPerHour`: 50,000 counts for one client in one hour from 8
    goroutines (under `-race`), then a flush: one row, `n` = 50,000. Count again and flush again:
    still one row, `n` = 50,001.
  - `TestRateLimitedPrunedAndReset`: a row older than the retention goes with `PruneLogs`;
    `ResetSystem` leaves no rows and an unflushed count does not come back on the next flush.
  - `TestRateLimitCountsTheRefusal` (api): a client over its limit gets 429 and the capture records
    `CountRateLimited` with its name; a request within the limit records nothing.
  - `TestUsageCountsEveryRelayedPath` (api): every entry of `passthroughPaths`, plus
    `/v1/chat/completions`, `/v1/messages` and `/v1/embeddings`, is in `store.UsagePaths`.
- [ ] **Step 2:** `go test ./internal/store ./internal/api -run 'RateLimited|RateLimitFlood|RateLimitCounts|EveryRelayedPath'`.
  Expected: FAIL, undefined `CountRateLimited`.
- [ ] **Step 3:** Implement: a mutex-guarded `map[hourClient]int` swapped out whole by
  `FlushRateLimited`. A failed flush puts the counts back and logs once with `slog.Warn`.
- [ ] **Step 4:** Same command with `-race`. Expected: PASS. Then `go test ./...`. Expected: PASS.
- [ ] **Step 5:** Commit `feat: count requests the rate limit turns away`.

### Task 3: The Usage page's figures

**Files:**
- Create: `internal/web/usage_page.go`, `internal/web/usage_page_test.go`

**Interfaces:**
- Consumes: `store.UsageHour`, `store.UsageScope`, `store.SpeedSample`, `store.RefusalHour`
  (Tasks 1–2); `humanNum`, `usageBarClass` (`usage.go`).
- Produces (pure functions; no store, no clock):

```go
type UsageFilter struct {
	Period string // "today", "24h", "7d" or "30d"
	Scope  store.UsageScope
}
func usageFilterFrom(q url.Values) UsageFilter // an unknown period reads "7d"; values trimmed

type usageSpan struct {
	From, To, PrevFrom, PrevTo time.Time
	Days                       []time.Time // local midnights, oldest first: the heatmap's rows
}
func usageSpanFor(period string, now time.Time, loc *time.Location) usageSpan

type usageInput struct {
	Filter    UsageFilter
	Span      usageSpan
	Loc       *time.Location
	Hours     []store.UsageHour   // [PrevFrom, To), every scope
	Refused   []store.RefusalHour // [PrevFrom, To)
	Speed     []store.SpeedSample // [From, To), scoped
	Oldest    time.Time
	HasOldest bool
}
func buildUsagePage(in usageInput) UsagePage

type UsagePage struct {
	Filter                   UsageFilter
	Range                    string   // "Fri 12 Dec 00:00 – now"
	Clients, Models, Engines []string // the selects' options: seen in [PrevFrom, To), plus the selected value
	Tiles                    []UsageTile
	Heat                     Heatmap
	ByClient, ByModel, ByEngine []Leader
	Speed                    []SpeedRow
	Outcomes                 []OutcomeRow
	Empty                    bool // nothing in [From, To) for this scope
}
type UsageTile struct{ Label, Value, Change, Hint string } // Change "" when not shown
type Heatmap struct {
	Measure string    // "tokens" or "requests"
	Hours   []string  // 24 column labels, "00".."23"
	Rows    []HeatRow
	Legend  string    // "log scale · 1 to 1.28M tokens"
}
type HeatRow struct {
	Day   string // "Thu 18"
	Cells []HeatCell
}
type HeatCell struct{ Class, Title string } // Class hm-0..hm-7 or hm-out
type Leader struct {
	Name                                   string
	Requests, Renders, Failed, Refused, Unreported int
	In, Out                                int64
	Bar                                    string
}
type SpeedRow struct{ Model, N, TTFT50, TTFT95, TPS50, Dur50, Dur95 string }
type OutcomeRow struct{ Label, N, Share, Note string }
```
- **Spans.** today: `[midnight, now)`, earlier `[midnight−1 day, now−1 day)`, one row. 24h:
  `[now−24h, now)`, earlier `[now−48h, now−24h)`, the two local days it touches. 7d: from the local
  midnight 6 calendar days back (`AddDate`), earlier the same span 7 days back
  (`From.AddDate(0,0,-7)`, `now.AddDate(0,0,-7)`), 7 rows. 30d: the same with 29 days back and 30
  days earlier, 30 rows.
- **Change.** It is shown only when `HasOldest` and `!Oldest.After(PrevFrom)`. It reads `+12%`,
  `−8%` (U+2212) or `±0%`, rounded to whole percents. It reads `new` when the earlier span had 0
  and this one has more, and is empty when both are 0. The hint says what it compares with.
- **Tiles**, in order: Requests, Input tokens, Output tokens, Renders, Failed, Unreported (hint
  "answered without token counts"). Numbers go through `humanNum`.
- **Heatmap.** It measures tokens (in + out), or requests when the scoped period has no tokens but
  has requests. Each UTC hour goes to the local day and hour it falls in, and hours that land
  together are summed. Hours outside `[From, To)`, and the hour a clock change skips, are `hm-out`
  with no title. Level: 0 for 0; 7 when the max is 1; else `1 + floor(6·ln v / ln max)`, at most 7.
  Title: `Thu 18 Dec, 14:00 · 12.3K tokens`.
- **Leaders.** Ranked by tokens, then requests, then name; at most 20 rows, the rest folded into
  one `Other (N)` row. Bars use `usageBarClass` over the heatmap's measure. `Refused` is quota plus
  rate limit in ByClient, and quota alone elsewhere.
- **Speed**, per model, ranked by N. TTFT comes from streamed samples with `TTFTMs > 0`. tok/s is
  `OutTokens·1000/(DurationMs−TTFTMs)` over streamed samples with `TTFTMs > 0`,
  `DurationMs > TTFTMs` and `OutTokens > 0`. Duration uses every sample. The percentile is nearest
  rank (`v[ceil(p·n)−1]` after sorting). p95 needs 20 values, else `—` (and a title saying so). Any
  figure without values reads `—`. Times read `850 ms` or `1.2 s`, and tok/s has one decimal.
- **Outcomes**, in order: Completed; Cut short ("the client left or the stream broke"); Failed
  ("engine or gateway error"); Refused: daily quota; Rejected ("bad request or unknown model"); each
  with its share of Requests. Then Refused: rate limit, a count with Note "turned away before the
  request log, so not in Requests", or N `not known per model or engine` when Scope.Model or
  Scope.Engine is set.

- [ ] **Step 1: Write the failing tests** (`loc := time.LoadLocation("Europe/Amsterdam")`):
  - `TestUsageFilterFrom`: `period=3d` reads 7d; client, model and engine are trimmed.
  - `TestUsageSpans` (table): at 2026-12-18 10:30 local, each period's From, To, PrevFrom, PrevTo
    and the number of Days, written out exactly.
  - `TestUsageSpanAcrossDST`: 7d at 2026-10-28 10:00 starts at 2026-10-22 00:00 local and has 7
    days; today at 2026-10-25 23:30 starts at 2026-10-25 00:00 local (24.5 h earlier).
  - `TestChangeNeedsAFullPreviousPeriod`: an oldest row after PrevFrom gives no Change on any tile;
    30d with `Oldest` 30 days back gives none; an empty log gives none; a full earlier span with
    100 then 112 requests gives `+12%`; 0 then 5 gives `new`.
  - `TestUsageTilesAndScope`: the client scope narrows every tile; Unreported is never added to
    zero tokens; Renders counts only renders.
  - `TestHeatmapLevelsAndTitles`: max 1,000 puts 1 at hm-1, 1,000 at hm-7 and 0 at hm-0; future hours
    of today are hm-out; one title written out exactly.
  - `TestHeatmapOnA25HourDay`: rows at 2026-10-25 00:00Z and 01:00Z (both 02:00 local) are summed
    into column 02; on 2026-03-29 column 02 is hm-out.
  - `TestHeatmapMeasuresRequestsForImages`: an engine scope with renders and no tokens gives Measure
    "requests".
  - `TestLeadersRankAndFold`: 23 clients give 20 rows plus `Other (3)`; the quota and rate-limit
    refusals of one client add up in its Refused.
  - `TestSpeedPercentiles`: 10 samples give a p50 and `—` for p95; 20 give both; a non-streamed
    sample counts for duration only; written-out values.
  - `TestOutcomesAddUp`: logged shares add up to 100%; the rate-limit row has its Note; with a model
    scope it reads `not known per model or engine`.
- [ ] **Step 2:** `go test ./internal/web -run 'UsageFilter|UsageSpan|ChangeNeeds|UsageTiles|Heatmap|Leaders|SpeedPercentiles|OutcomesAddUp'`.
  Expected: FAIL, undefined `usageSpanFor`.
- [ ] **Step 3:** Implement `usage_page.go`.
- [ ] **Step 4:** Same command. Expected: PASS.
- [ ] **Step 5:** Commit `feat(usage): the figures of the Usage page`.

### Task 4: The Usage page

**Files:**
- Create: `internal/web/usage_handlers.go`, `internal/web/usage_handlers_test.go`,
  `templates/usage.html`, `internal/store/usage_bench_test.go`
- Modify: `internal/web/server.go` (routes), `internal/web/pages.go` (`pageTemplates`,
  `UsagePageData`), `templates/base.html` (sidebar), `templates/dashboard.html` (usage panel link,
  quota note), `internal/web/quota_panel.go`, `templates/engines.html` (oMLX Usage tab and
  `render-usage`), `static/gateway42.css`
- Test: `internal/web/usage_handlers_test.go`, `internal/web/dashboard_check_test.go`

**Interfaces:**
- Consumes: Tasks 1–3.
- Produces: `GET /admin/usage` (`handleUsagePage`) and `GET /admin/usage.csv` (`handleUsageCSV`),
  both with the query `period, client, model, engine`. `UsagePageData{BaseData; UsagePage; Err
  string}`.
- CSV header, exactly: `day,client,model,engine,requests,renders,input_tokens,output_tokens,unreported,failed,refused_quota,refused_rate_limit`.
  There is one row per local day, client, model and engine in `[From, To)` within the scope. With
  no model or engine in the scope, each client's rate-limit refusals add rows per day with model
  and engine empty. Rows are sorted by day, client, model and engine. A cell starting with `=`, `+`,
  `-`, `@`, `\t` or `\r` gets a leading `'`. The filename is
  `gateway42-usage-<period>-<YYYYMMDD>.csv`.
- The quota note reads: `A day's quota runs from midnight UTC, which is 01:00 here.` (the local
  clock of the next UTC midnight).

- [ ] **Step 1: Write the failing tests:**
  - `TestUsagePageAdminOnly`: no session redirects to `/` for both routes.
  - `TestUsagePageShowsTheFigures`: seeded rows give the h1 "Traffic through gateway42"; the six
    tiles; `data-period="7d"` marked current; a heatmap with 7 rows; the three leaderboards; and the
    sidebar's Usage link with `aria-current="page"`.
  - `TestUsagePageFilters`: `?client=a&period=today` narrows every figure and keeps the selects
    on "a"; an unknown client shows as selected and the page reads "Nothing went through gateway42
    in this period."
  - `TestUsageKeepsDeletedClientsAndEngines`: rows of a client and an engine that no longer exist
    show by name in the leaderboards and options.
  - `TestUsagePageWhenTheLogCannotBeRead`: a broken reader (`breakReads`) gives 200 with "Cannot
    read the request log" and no figures.
  - `TestUsageCSV`: the header; one row per day × client × model × engine with exact values; the
    filters apply; the rate-limit rows appear without a model or engine scope and not with one.
  - `TestUsageCSVDefusesFormulas`: a requested model `=HYPERLINK("x")` and a client `+cmd` come out
    as `'=HYPERLINK("x")` and `'+cmd`; a model `-` comes out `'-`.
  - `TestDashboardLinksToUsage`: the token-usage panel links `/admin/usage?period=7d` (it follows
    the panel's window), and the quota panel carries the UTC note.
  - `TestEngineUsageTabsLinkToUsage`: the mfluxible Usage tab links
    `/admin/usage?period=30d&engine=<name>`; oMLX's says it is oMLX's own count and links the same
    way.
- [ ] **Step 2:** `go test ./internal/web -run 'UsagePage|UsageKeeps|UsageCSV|LinksToUsage'`.
  Expected: FAIL (404 on `/admin/usage`).
- [ ] **Step 3:** Implement. The handler reads `UsageHours(PrevFrom, To)`, `RateLimitedHours`,
  `SpeedSamples(From, To, scope)` and `OldestRequestLog` with `time.Now()` and `time.Local`. The
  filter form submits on change (a small script) and has a Show button for no-script. The heatmap
  is a `<table>` with a caption, and hm-1..hm-7 are steps of the accent over the surface
  (`color-mix(in oklab, var(--gw-accent) N%, var(--gw-surface))`, N = 12, 25, 38, 52, 66, 82, 100)
  in both themes. hm-0 is the surface with a hairline border; hm-out is transparent. The tiles
  reuse the dashboard's tile classes.
- [ ] **Step 4:** Same command. Expected: PASS. Then `go test ./...`. Expected: PASS.
- [ ] **Step 5: Measure.** `BenchmarkUsageQueries30Days` (`internal/store`): 300,000 rows across 30
  days, 10 clients, 8 models and 2 engines, inserted in one transaction. Each op runs UsageHours
  over 60 days, RateLimitedHours, SpeedSamples over 30 days and OldestRequestLog. Run
  `go test ./internal/store -run '^$' -bench UsageQueries30Days -benchtime 3x`. Expected: under
  1 s/op; record the figure in the ledger. From 1 to 3 s: a ruling, and carry on. Over 3 s: stop and
  report, because the spec's fallback (an hourly roll-up the monitor maintains) is a design change.
- [ ] **Step 6:** Commit `feat(usage): the Usage page, its CSV, and links to it`.

### Task 5: One search for every log

**Files:**
- Create: `internal/store/requestsearch.go`, `internal/store/requestsearch_test.go`,
  `internal/web/logs_page.go`, `internal/web/logs_page_test.go`
- Modify: `internal/host/logtail.go` (`Terms`, used by `FilterLog`), `internal/web/handlers.go`
  (`handleAdminLogsData`, `handleAdminSystemLogs`, `handleAdminSystemLogsExport` move to
  `logs_page.go`), `internal/store/db.go` (remove `RequestLogsCount` and `RequestLogsPage` once
  unused, with their tests)
- Test: `internal/host/logtail_test.go`, `internal/store/requestsearch_test.go`,
  `internal/web/logs_page_test.go`

**Interfaces:**
- Produces:

```go
func Terms(q string) (pos, neg []string) // host: lower-cased fields; "-x" excludes x; a lone "-" is a word

const (
	RequestLevelAll     = 0 // every request
	RequestLevelProblem = 1 // status >= 400 or outcome <> ''
	RequestLevelFailed  = 2 // status >= 500 or upstream_error <> ''
)
type RequestLogQuery struct {
	Words, Not []string
	MinLevel   int
}
type RequestLevelCounts struct{ All, Problem, Failed int } // within the words
func (s *Store) RequestLogsFind(q RequestLogQuery, limit, offset int) ([]RequestLogRow, RequestLevelCounts, error)
```
- **Search rules.** A word matching `^req_[0-9a-f]{16}$` means `request_id = ?`. Other words of 3+
  characters go to FTS as AND-ed quoted phrases when FTS is on. Shorter words, and every word when
  FTS is off, are `LIKE` across the five indexed columns (`ESCAPE '\'`, with `%`, `_` and `\`
  escaped). Each `-word` is `NOT (… LIKE …)` across the same columns.
- Both JSON endpoints answer `{logs, total, page, pages, levels: [{key, label, n, on}]}`, 25 a page,
  with `q`, `level` and `page`. Request levels are `info` "All", `warning` "Problems", `error`
  "Failed". Gateway levels are `debug`, `info`, `warning`, `error` (an entry's level by its prefix
  DEBUG, INFO, WARN, ERROR). The default is `info` for both. The system-log export takes the same
  `q` and `level`.

- [ ] **Step 1: Write the failing tests:**
  - `TestTerms` (table): `"a -b  C"` gives pos [a c], neg [b]; `"-"` gives pos [-].
  - `TestRequestSearchWordsAndExclusions`: rows for clients "alpha", "beta" and engine "omlx";
    `alpha omlx` finds alpha's omlx rows only; `omlx -alpha` finds the rest; run with FTS on and off
    (`s.fts5 = false`), same results.
  - `TestRequestSearchFindsARequestID`: `req_0123456789abcdef` finds exactly its row.
  - `TestRequestSearchTakesAnyTextLiterally`: `ab`, `"`, `%`, `_`, `OR`, `NEAR(`, `*`, `-` and
    `a"b` each return without error and match only rows containing that literal text.
  - `TestRequestLevels`: counts for All, Problem and Failed over seeded rows; MinLevel narrows the
    rows and the total.
  - `TestLogsDataEndpoint`: `?q=&level=warning&page=2` gives 25-row pages, the `levels` array with
    `on` on warning, and 401 without a session.
  - `TestGatewayLogFilter`: words, exclusions and the level floor over a seeded `logging.Buffer`;
    the export applies the same filter.
- [ ] **Step 2:** `go test ./internal/host ./internal/store ./internal/web -run 'Terms|RequestSearch|RequestLevels|LogsDataEndpoint|GatewayLogFilter'`.
  Expected: FAIL, undefined `Terms`.
- [ ] **Step 3:** Implement. `FilterLog` calls `Terms` (its tests unchanged).
- [ ] **Step 4:** Same command. Expected: PASS. Then `go test ./...`. Expected: PASS.
- [ ] **Step 5:** Commit `feat(logs): words and -words, levels, and request ids in every log search`.

### Task 6: The Logs page

**Files:**
- Modify: `internal/web/logs_page.go`, `internal/web/handlers.go` (`handleAdminLogs`),
  `internal/web/pages.go` (`LogsData`), `internal/web/engines_service.go` (`handleServiceLog`:
  `short=1`), `templates/logs.html`, `templates/engines.html` (`service-tab`, `service-log`, its
  script), `static/gateway42.css`
- Test: `internal/web/logs_page_test.go`, `internal/web/engines_service_test.go`

**Interfaces:**
- Consumes: Task 5's endpoints; the existing `/admin/engines/{id}/service/log` fragment.
- Produces:

```go
type LogSource struct {
	Key, Label, Href string // "requests" | "gateway" | "engine-3"; "Requests", "Gateway", the engine's name
	Current          bool
}
type LogsData struct {
	BaseData
	Sources       []LogSource
	Source        string // the current Key
	EngineID      int    // set for an engine source
	Search, Level string
}
```
- The sources are Requests, Gateway, then every engine whose kind has a service and that is local,
  in the engine list's order. A `source` the page does not offer falls back to Requests with the
  flash "There is no log for that engine on this Mac."
- **Toolbar per source.** Requests: Export CSV, Reset System (its existing confirm). Gateway: Export
  CSV, Clear. An engine: Repeated problems, Download. Every source has the filter
  (`Filter: words, -exclude`) and Follow (on).
- The script keeps `source`, `q` and `level` in the address (`history.replaceState`), so a reload
  or a link with `?q=req_…` lands on the same view. Follow reloads every 3 s and unticks itself on
  a page past the first.
- `short=1` on the engine log gives the last 20 entries at info and above, without the level
  buttons. The engine page's Host & logs card loads it, keeps Follow and Download, drops the filter
  and Repeated problems, and links `Search, levels and repeated problems: Logs page` to
  `/admin/logs?source=engine-<id>`.

- [ ] **Step 1: Write the failing tests:**
  - `TestLogsPageListsEverySource`: a local oMLX, a local mfluxible and a remote OpenAI-compatible
    engine give Requests, Gateway, oMLX, mfluxible (no remote); `?source=engine-<oMLX id>` marks it
    current and puts its id on the card.
  - `TestLogsPageFallsBackForAnUnknownSource`: `?source=engine-99` shows Requests and the flash.
  - `TestLogsPageKeepsTheSearch`: `?q=req_0123456789abcdef` fills the filter.
  - `TestEngineLogShortTail`: 50 log lines give 20, no `hl-levels`, and the link to the Logs page.
  - `TestEnginePageLinksToTheLogsPage`: the Host & logs tab has no `svc-log-q` and no
    `svc-log-group`, and does have the link.
- [ ] **Step 2:** `go test ./internal/web -run 'LogsPage|EngineLogShortTail|LinksToTheLogsPage'`.
  Expected: FAIL.
- [ ] **Step 3:** Implement. The engine source reuses the engine page's log script, moved into
  `logs.html` and pointed at the source's id.
- [ ] **Step 4:** Same command. Expected: PASS. Then `go test ./...`. Expected: PASS.
- [ ] **Step 5:** Commit `feat(logs): one Logs page for every log`.

### Task 7: Documentation, and a walk through the pages

**Files:**
- Modify: `README.md`, `templates/help.html`,
  `docs/superpowers/specs/2026-12-17-omlx-manager-into-gateway42-design.md` (Phase 4 "as built",
  with "What the code settles"; the status line), `internal/web/help_page_test.go` if it pins
  sections

- [ ] **Step 1:** README and Help: the Usage page (what counts as a request, unreported, the
  comparison rule, the heatmap's log scale, the CSV columns, rate-limit refusals counted per client
  per hour), the Logs page (sources, levels, search syntax, request ids, Follow), and the quota
  running on UTC days. Spec: Phase 4 rewritten as built, with this plan's "What the code settles"
  and calls. Run `go test ./internal/web -run Help`. Expected: PASS. Commit
  `docs: the Usage and Logs pages`.
- [ ] **Step 2: Walk.** Use a throwaway server on another port with a scratch database (`PORT=`,
  `GW42_DB_PATH=`), seeded with two weeks of request rows and a few refusals, and fake engines only.
  Walk through it with Playwright at 1280 and 390 px, light and dark:
  - Usage: each period, each filter, an empty selection, and the CSV download.
  - Heatmap: tooltips, and the legend.
  - Logs: each source, levels, a search with a request id, Follow, Repeated problems on an engine
    log.
  - The engine page's short tail and its link, and the dashboard's link.

  Never trigger the browser's own confirm dialogs (Reset System, Clear). Fix what the walk shows,
  each with a test first. Delete the throwaway harness. Commit
  `fix: what the walk through the Usage and Logs pages showed`.
- [ ] **Step 3:** `gofmt -l .` (empty), `go vet ./...`, `golangci-lint run ./...` ("0 issues."),
  `go test -race ./... -count=1`. Expected: all pass.
