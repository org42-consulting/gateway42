# The oMLX gaps (phase 2) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The oMLX pages say what an action costs before it runs, what each model is doing, why the
box is slow, what can be deleted, and what keeps going wrong in the log.

**Architecture:** New readings go into `internal/omlx` (Splash, load plan, storage) and
`internal/host` (wait for launchd, log groups) as pure functions over data gateway42 already fetches.
A new `internal/diagnose` package holds the "why is it slow?" rules, ported from omlx-manager. The web
package renders them in the existing tabs; the dashboard takes two of the findings. No new tables, no
new background work.

**Tech Stack:** Go, `html/template`, SQLite (existing `internal/store`), gorilla/mux; no new
dependencies, no front-end libraries.

**Spec:** `docs/superpowers/specs/2026-12-17-omlx-manager-into-gateway42-design.md` (sections
"Phase 2: the oMLX gaps", "Anti-goals", "Constraints", "Errors and states").

## Corrections to the spec

Checked on 2026-12-17 in the source of oMLX 0.8.6rc2 as Homebrew installs it. Task 8 writes these
into the spec.

1. **`omlx start` is not a third supervisor on a box.** A Homebrew install runs `brew services start
   omlx`, which gateway42 already knows. Only the oMLX.app (DMG) build manages its own server.
2. **"Start from nothing" is left out (user, 2026-12-17).** The box installs the Homebrew formula,
   so Start already works there, also when oMLX is down or unregistered. Writing a new
   LaunchAgent could only happen on a Mac without the formula, and would be the one action on these
   pages that installs software to run at every login. Task 5 says what to do there instead.
3. **Splash cannot be asked directly.** oMLX starts Splash itself, on a random port with a random key
   it keeps in memory. `GET /admin/api/global-settings` reports, under `external_engines.splash`, the
   version and per served model the memory and budget. The draft, the yield and the
   acceptance are reported nowhere gateway42 can read, so they are not shown.
4. **oMLX's `last_access` is no "last used".** It is kept in memory and set to 0 on every unload, so
   each unloaded model would read "never used" and be offered for deletion. The storage view uses
   oMLX's usage history (`/admin/api/usage`, kept 400 days).
5. **`load_seconds_per_gb_estimate` is seconds per GiB** (2^30 bytes of resident size). Today's load
   preview multiplies by 10^9 bytes and comes out 7% high.
6. **Speed is compared per model**, from `request_logs`. `engine_samples` holds no speed, and an
   average over all models drops whenever someone switches to a larger one.

## Global Constraints

- A figure oMLX did not report is left out or reads "not available"; never a zero or a guess.
- Every field added here is optional: oMLX 0.7.x sends neither `external_engines` nor live rows.
- A suggestion to delete a model needs proof that it was not used. No proof, no suggestion.
- Stop and Restart always confirm; Start never does.
- Templates carry no inline styles or inline event handlers beyond the ones already there; swapped
  fragments are covered by listeners on their container.
- Copy is English, for an office admin: what it means and what to do first, engine terms as evidence.
- Sizes use the existing `bytes` helper (decimal GB), as the rest of the engine pages do.
- Host tools only through `host.Runner`; tests never touch this Mac. No test and no manual check
  contacts port 4200 or 8000, or runs `brew` or `launchctl`.
- Log text is masked with `host.MaskSecrets` before it is grouped, filtered or shown.
- The installer contract of phase 1 stays.
- Before every commit: `gofmt -l .` empty, `go vet ./...`, `go test ./...`, and `golangci-lint run`
  (phase 1 skipped the last one and CI failed on it).

## Review Focus

- **A model only used through an alias or an exposed profile, or only as a draft for another model**:
  never listed as unused. Test in Task 4: `TestStorageCountsAliasesProfilesAndDrafts`.
- **oMLX's usage history is off, unreadable or younger than 30 days**: the view says it cannot tell,
  and offers nothing for deletion. Test in Task 4: `TestStorageWithoutEnoughHistorySuggestsNothing`.
- **The admin switches to a larger, slower model**: no "slower than usual". Test in Task 6:
  `TestModelSpeedsAreComparedPerModel`.
- **Stop pressed while oMLX hangs**: the confirmation says its work is not known; it never shows the
  last figures as current. Test in Task 5: `TestStopCostWhenNotAnswering`.
- **An older oMLX**: Overview, Models and the load preview render without Splash, live speed or a
  load estimate, and show no "0 s". Tests in Task 1 (`TestSnapshotWithoutLiveRows`), Task 2
  (`TestNoSplashPanelOnOlderOMLX`), Task 3 (`TestPlanLoadWithoutEstimate`).

---

## File map

| File | Responsibility |
|---|---|
| `internal/omlx/types.go`, `snapshot.go` | New optional fields; live rows; profiles counted once |
| `internal/omlx/splash.go` (new) | Splash as oMLX reports it |
| `internal/omlx/fit.go` (new) | `PlanLoad`, `ReloadSeconds` |
| `internal/omlx/storage.go` (new) | `BuildStorage` |
| `internal/host/service.go` | `WaitGone` |
| `internal/host/loggroup.go` (new) | `GroupLog` and its hints |
| `internal/diagnose/diagnose.go` (new) | Facts, rules, verdict |
| `internal/store/monitor.go` | `ModelSpeeds` |
| `internal/web/hints.go` (new) | One-line hints for engine errors |
| `internal/web/stopcost.go` (new) | The lines of the Stop and Restart confirmation |
| `internal/web/slow.go` (new) | Facts from an overview, the monitor and the store |
| `internal/web/engines_models.go`, `engines_header.go`, `engines_service.go`, `engines_page.go`, `dailycheck.go`, `omlx.go`, `server.go` | Wiring, one new route |
| `templates/engines.html`, `dashboard.html`, `help.html`, `static/gateway42.css` | Pages |

---

### Task 1: Live activity on the Overview

**Files:**
- Modify: `internal/omlx/types.go`, `internal/omlx/snapshot.go`, `templates/engines.html` (Loaded
  models card), `static/gateway42.css`
- Test: `internal/omlx/snapshot_test.go`, `internal/web/engines_page_test.go`

**Interfaces:**
- Produces: `ModelStatus` gains `ModelAlias string` (`model_alias`), `SourceModelID string`
  (`source_model_id`), `ExternalEngine string` (`external_engine`; JSON null stays "").
- `LoadedModel` gains `LiveTPS float64` (`live_tps`, sum of `tokens_per_second` over its generating
  rows; -1 = not reported), `PrefillPct int` (`prefill_pct`, sum of `processed` over sum of `total`;
  -1 = not reported), `Splash bool`, and the method `Doing() string`: "loading", "prefilling",
  "generating", "active" or "idle", in that order of precedence.
- `Overview` gains `LoadSecPerGiB float64` (`load_sec_per_gib`, 0 = unknown).

- [ ] **Step 1: Write the failing tests**
  - `TestSnapshotReadsLiveRows`: generating rows with 31.5 and 10.0 tok/s give `LiveTPS` 41.5; a
    prefilling row 500 of 2000 gives `PrefillPct` 25 and `Doing()` "prefilling".
  - `TestSnapshotWithoutLiveRows`: `generating: [{}]` gives `LiveTPS` -1, `PrefillPct` -1 and
    `Doing()` "generating".
  - `TestSnapshotCountsAProfileOnce`: a loaded model `a` and a profile `a:fast` with
    `source_model_id: "a"` give one entry in `Overview.Models`; the profile's activity is not lost
    when only the profile's row has it.
  - `TestOverviewShowsWhatEachModelDoes`: the page has "Generating · 42 tok/s", "Reading the prompt ·
    25%" and "Idle 4m", and for the model without rows "Generating" with no "tok/s" beside it.
- [ ] **Step 2:** `go test ./internal/omlx ./internal/web -run 'Snapshot|WhatEachModel'`. Expected: FAIL, unknown fields.
- [ ] **Step 3:** Add the fields and fill them in `Snapshot`; skip entries with a `SourceModelID` in
  the loaded list. Template: state word first, then speed or progress, then "· N running · N waiting"
  when there is more than one request or any waiting, then size and tags.
- [ ] **Step 4:** Same command. Expected: PASS. Then `go test ./...`. Expected: PASS.
- [ ] **Step 5:** Commit `feat(overview): what each loaded model is doing now`.

### Task 2: Splash on the Overview

**Files:**
- Create: `internal/omlx/splash.go`, `internal/omlx/splash_test.go`
- Modify: `internal/omlx/snapshot.go`, `templates/engines.html`
- Test: also `internal/web/engines_page_test.go`

**Interfaces:**
- Consumes: `LoadedModel.Splash` (Task 1).
- Produces:

```go
type Splash struct {
	Version, Label string
	Models         []SplashModel
}
type SplashModel struct {
	ID                    string
	MemoryBytes, Budget   int64 // 0 = not reported
}
// GetSplash reads external_engines.splash from oMLX's global settings into a
// struct with only these fields: the rest of that answer holds keys.
func GetSplash(ctx context.Context, a *engine.OpenAICompatAdapter) (*Splash, error)
```
- `Overview` gains `Splash *Splash` (`splash,omitempty`); set by `Snapshot` after its six calls, and
  only when a loaded model has `Splash`. A failed read leaves it nil and adds nothing to `Errors`.

- [ ] **Step 1: Write the failing tests**
  - `TestGetSplash`: version "1.6.1", one model, 38e9 of 45e9.
  - `TestSnapshotAsksForSplashOnlyWhenServing`: with no `external_engine: "splash"` the fake records
    no call to `/admin/api/global-settings`.
  - `TestNoSplashPanelOnOlderOMLX`: an answer without `external_engines` renders no "Splash" heading.
  - `TestSplashPanel`: "Splash 1.6.1", "Qwen4-35B · 38.0 GB of its 45.0 GB budget".
- [ ] **Step 2:** `go test ./internal/omlx ./internal/web -run Splash`. Expected: FAIL, undefined `GetSplash`.
- [ ] **Step 3:** Implement, with the same 2 s bound as the other calls. The card carries one line:
  "Splash is the faster engine oMLX uses for some models. oMLX starts and stops it by itself."
- [ ] **Step 4:** Same command. Expected: PASS. Then `go test ./...`. Expected: PASS.
- [ ] **Step 5:** Commit `feat(overview): the models Splash serves, as oMLX reports them`.

### Task 3: Will it fit, before a load

**Files:**
- Create: `internal/omlx/fit.go`, `internal/omlx/fit_test.go`
- Modify: `internal/web/engines_models.go`, `templates/engines.html` (`models-list`, `loadPreview`)
- Test: also `internal/web/engines_models_test.go`

**Interfaces:**
- Consumes: `ModelStatus.SourceModelID` (Task 1).
- Produces:

```go
type Fit struct {
	Need    int64    // bytes; 0 = unknown
	Free    int64    // bytes under the live ceiling; -1 = ceiling unknown
	Seconds float64  // 0 = unknown
	Evict   []string // what oMLX would likely unload, least recently used first
	Enough  bool     // fits, or fits once Evict is gone; true when unknown
}
func PlanLoad(target ModelStatus, ms ModelsStatus) Fit
// ReloadSeconds is size at secPerGiB; 0 when either is unknown.
func ReloadSeconds(size int64, secPerGiB float64) float64
```
- `ModelRow` gains `LoadText, LoadWarn string`, rendered as `data-load-text` / `data-load-warn`;
  `loadPreview` shows those two and computes nothing. The three `data-mem-*` / `data-sec-per-gb`
  attributes go.

Candidates: loaded, not pinned, not a profile, not the target; oldest `LastAccess` first (oMLX's own
`_find_lru_victim`), taken until the shortfall is covered. Copy:

- `Needs about 4.0 GB; 27.0 GB is free. Loading takes about 7 s.` (a part that is unknown is left out)
- `It does not fit beside what is loaded. oMLX will probably unload old-one (18.0 GB) first: it was used longest ago.`
- `It does not fit, even with every model that is not pinned unloaded. oMLX will probably refuse it.`

- [ ] **Step 1: Write the failing tests**
  - `TestPlanLoad` (table): fits; needs one eviction, and the oldest is chosen over a larger newer
    one; needs two; a pinned model is never chosen; not enough; no ceiling gives `Free` -1, no
    eviction, `Enough` true.
  - `TestPlanLoadWithoutEstimate`: `Seconds` 0 and the page text has no "Loading takes".
  - `TestReloadSecondsIsPerGiB`: 4 GiB at 2.0 is 8 s.
  - `TestLoadPreviewText`: the row for `zeta` (4e9 bytes, 2.0 s/GiB, 27e9 free) carries the first copy
    line exactly.
- [ ] **Step 2:** `go test ./internal/omlx ./internal/web -run 'PlanLoad|Reload|LoadPreview'`. Expected: FAIL, undefined `PlanLoad`.
- [ ] **Step 3:** Implement; change the list's "s/GB" label to "s/GiB".
- [ ] **Step 4:** Same command. Expected: PASS. Then `go test ./...`. Expected: PASS.
- [ ] **Step 5:** Commit `feat(models): a load says whether it fits and what would go`.

### Task 4: What the models take on disk

**Files:**
- Create: `internal/omlx/storage.go`, `internal/omlx/storage_test.go`
- Modify: `internal/web/engines_models.go`, `internal/web/server.go`, `templates/engines.html`,
  `static/gateway42.css`
- Test: also `internal/web/engines_models_test.go`

**Interfaces:**
- Consumes: `ModelAlias`, `SourceModelID` (Task 1); `omlx.GetUsage`.
- Produces:

```go
type StorageRow struct {
	ID       string
	Size     int64
	SharePct int
	Use      string // "in memory now", "in the last 30 days", "30 to 90 days ago", "not in 90 days", "not known"
	Keep     string // why it is not suggested: "loaded", "pinned", "favourite", "draft model", ""
	Unused   bool
}
type Storage struct {
	Rows       []StorageRow // largest first
	Total      int64
	Reclaim    int64
	Suggested  int
	Known      bool   // the history proves 30 days of use
	WhyUnknown string // set when !Known
}
// BuildStorage takes the usage of 30 and 90 days; nil = could not be read.
func BuildStorage(ms ModelsStatus, u30, u90 *Usage, now time.Time) Storage
```
- Route: `GET /admin/engines/{id:[0-9]+}/models/storage`, fragment `models-storage`.

Rules: profiles (`SourceModelID` set) and entries of size 0 get no row. Use under a model's id, its
alias or any of its profiles is use of that model. `Known` needs both usages enabled and
available, and a day with requests in `u90.Daily` at least 30 days before `now`. `Unused` needs
`Known`, no use in 30 days, `Keep` empty, not loading, and `ModelType` one of `llm`, `vlm`,
`embedding`, `reranker` (oMLX counts every request to those; live audio is not certain).

Copy: `9 models take 412.6 GB. 3 were not used in the last 30 days: deleting them frees 96.1 GB.` ·
`9 models take 412.6 GB. Every model was used in the last 30 days or is kept for another reason.` ·
`oMLX's usage history is shorter than 30 days, so gateway42 cannot tell which models are unused.` ·
`oMLX's usage history is turned off or could not be read, so gateway42 cannot tell which models are unused.`

- [ ] **Step 1: Write the failing tests**
  - `TestStorageOrdersAndSums`: largest first, shares of the total, a profile not counted twice.
  - `TestStorageSuggestsOnlyTheUnused` (table): loaded, pinned, favourite, helper, loading, audio and
    recently used models are not suggested; the one that is none of these is.
  - `TestStorageCountsAliasesProfilesAndDrafts`.
  - `TestStorageWithoutEnoughHistorySuggestsNothing` (table): nil, disabled, unavailable, first day 12
    days ago. Each gives `Known` false, `Suggested` 0 and its sentence.
  - `TestStorageFragment`: 401 without a session; the Delete button only on rows that are not loaded,
    and it opens the same "cannot be undone" confirmation as the list's.
- [ ] **Step 2:** `go test ./internal/omlx ./internal/web -run Storage`. Expected: FAIL, undefined `BuildStorage`.
- [ ] **Step 3:** Implement. On the Models tab a pair of buttons, "All models" and "Disk space",
  switches the card's body; the storage fragment loads when first opened and after a delete. Its rows
  use the `.ml-row` / `data-act` markup, so the existing delete handling serves both.
- [ ] **Step 4:** Same command. Expected: PASS. Then `go test ./...`. Expected: PASS.
- [ ] **Step 5:** Commit `feat(models): what each model takes on disk and which are unused`.

### Task 5: Stop and Restart say what they cost

**Files:**
- Create: `internal/web/stopcost.go`, `internal/web/stopcost_test.go`
- Modify: `internal/host/service.go`, `internal/web/engines_header.go`,
  `internal/web/engines_service.go`, `templates/engines.html` (`engine-head`, `service-status`, the
  header script)
- Test: `internal/host/service_test.go`, `internal/web/engines_header_test.go`,
  `internal/web/engines_service_test.go`

**Interfaces:**
- Consumes: `Overview.LoadSecPerGiB` (Task 1), `omlx.ReloadSeconds` (Task 3).
- Produces:

```go
// WaitGone waits until launchd no longer knows label. A launchctl that gives
// no answer is asked again: only "no such service" is gone.
func WaitGone(ctx context.Context, r Runner, label string, wait, tick time.Duration) error

// stopCost is what stopping (or restarting) oMLX takes away, a line each.
func stopCost(o omlx.Overview, sup *host.Supervisor, verb string) []string
```
- `HeaderView` gains `StopCost, RestartCost []string`, rendered in `<div hidden data-cost="stop">` and
  `"restart"` as `<p>` lines; the header script clones them into the confirmation in place of
  `data-warn`.

Copy, in this order:
- `2 requests are running and 1 is waiting. They fail.` / `No request is running.`
- `2 models leave memory: a (18.1 GB) and b (4.0 GB). Loading them again takes about 40 s.` (more than
  four: three names "and 4 more"; no estimate: no second sentence)
- not `StateRunning`: `oMLX does not answer, so what it is doing now is not known.` replaces both
- stop, brew: `It stays down, also after the Mac restarts, until someone starts it here.`
- stop, agent: `It stays down until someone starts it here. After a restart of the Mac, launchd may start it again.`
- restart: `It starts again by itself.`

- [ ] **Step 1: Write the failing tests**
  - `TestStopCost` (table) over the copy above, singular and plural.
  - `TestStopCostWhenNotAnswering`: an overview with `Stale` and old figures yields none of them.
  - `TestWaitGone`: a runner whose `launchctl print` finds the label twice, gives no answer once, then
    exits 113 returns nil after four calls; one that always finds it returns an error.
  - `TestAgentStopWaitsForLaunchd`: after `bootout`, the action answers only once `launchctl print`
    no longer finds `com.omlx.serve`; if it still does when the wait ends, the answer is OK with
    `oMLX stopped, but launchd has not finished. Wait a minute before starting it again.`
  - `TestHeaderCarriesTheCost`: both blocks are in the fragment, and the buttons stay as they were.
  - `TestServiceStatusWithoutSupervisor`: with nothing to start, the card reads `gateway42 can start
    and stop oMLX when Homebrew installed it. If oMLX.app runs it, use the app's own menu.`
- [ ] **Step 2:** `go test ./internal/host ./internal/web -run 'StopCost|WaitGone|AgentStop|Carries|WithoutSupervisor'`. Expected: FAIL, undefined `WaitGone`.
- [ ] **Step 3:** Implement. `WaitGone` runs only after a `bootout`; `brew services` waits itself. It
  shares the action's `svcWait` and `svcTick`.
- [ ] **Step 4:** Same command. Expected: PASS. Then `go test ./...`. Expected: PASS.
- [ ] **Step 5:** Commit `feat(service): stop and restart say what they take away`.

### Task 6: Why is it slow?

**Files:**
- Create: `internal/diagnose/diagnose.go`, `internal/diagnose/diagnose_test.go`,
  `internal/web/slow.go`, `internal/web/slow_test.go`
- Modify: `internal/store/monitor.go`, `internal/web/engines_page.go`, `internal/web/dailycheck.go`,
  `internal/web/handlers.go`, `templates/engines.html`, `static/gateway42.css`
- Test: also `internal/store/monitor_test.go`, `internal/web/dailycheck_test.go`

**Interfaces:**
- Consumes: `Overview` (Task 1), `monitor.Snapshot.Host`.
- Produces:

```go
package diagnose

type Level int // Info, Warn, Crit
type Finding struct {
	Key                 string // "loading", "queue", "pressure", "memory", "thermal", "slower", "cpu", "gpu", "cache", "idle"
	Level               Level
	Title, Detail, Hint string
}
type Speed struct{ Model string; Now, Best float64 } // tok/s
type Idle struct{ ID string; Seconds float64; Bytes int64 }
type Facts struct {
	Active, Waiting, Loading, Loaded int
	CachePct                         float64 // negative = unknown
	Requests                         int64
	Pressure                         string // "" = unknown
	MemUsed, MemSoft                 int64
	CPU, GPU, MemPct                 float64 // negative = unknown
	Thermal                          string
	Speeds                           []Speed
	Idle                             []Idle
}
func Analyze(f Facts) []Finding     // worst first, else in rule order
func Verdict(fs []Finding) string
```
```go
// package store: output speed per model from the request log. Now is the
// average over the last hour, Best the best of the 24 hours before it, each
// from at least 3 streamed requests; a model without both is left out.
type ModelSpeed struct{ Model string; Now, Best float64 }
func (s *Store) ModelSpeeds(engineName string, now time.Time) ([]ModelSpeed, error)
```

Rules, thresholds and order come from `omlx-manager/diagnose/diagnose.go`, with three changes: the
"server is not answering" rule goes (the page already says so); "slower" fires per model at
`Now < 0.5 * Best`; "cpu" also needs `Active > 0`. Hints name gateway42's own places ("the Models
tab", "the Server card in Settings"), not omlx-manager's keys.

- [ ] **Step 1: Write the failing tests**
  - Port `diagnose_test.go` with its table cases; add `TestUnknownReadingsFireNothing` (every figure
    negative or empty gives no finding) and `TestCPURuleNeedsARunningRequest`.
  - `TestModelSpeedsAreComparedPerModel`: `small` at 80 tok/s yesterday and `large` at 20 now yields no
    pair below half; `small` at 30 now and 80 before does. Two requests in the last hour: left out.
  - `TestOverviewSaysWhyItIsSlow`: hard pressure shows "Model memory is at its hard limit" with its
    evidence; with nothing wrong the card reads `Nothing in the readings explains slowness.`
  - `TestNoWhySlowCardWhenDown`, and none for an `openai_compat` engine.
  - `TestDailyCheckListsSlowness`: a "slower" finding becomes a Needs attention item of severity
    "info" with the action "Open the engine"; the headline and the badge count do not change; "queue",
    "pressure", "memory" and "thermal" findings do not appear there (alerts cover them).
- [ ] **Step 2:** `go test ./internal/diagnose ./internal/store ./internal/web -run 'Analyze|Verdict|Unknown|CPURule|ModelSpeeds|Slow'`. Expected: FAIL, no package `diagnose`.
- [ ] **Step 3:** Implement. Host readings older than two ticks count as unknown. The dashboard
  computes the findings from the monitor's snapshot and `ModelSpeeds` only, so it still waits on no
  engine. A failed query means no finding, and is logged.
- [ ] **Step 4:** Same command. Expected: PASS. Then `go test ./...`. Expected: PASS.
- [ ] **Step 5: Mutation check.** Make the "slower" rule compare across models, then drop
  `Active > 0`. Expected: one named test fails for each. Restore.
- [ ] **Step 6:** Commit `feat(overview): why is it slow, with the evidence`.

### Task 7: Repeated problems, and hints with errors

**Files:**
- Create: `internal/host/loggroup.go`, `internal/host/loggroup_test.go`, `internal/web/hints.go`,
  `internal/web/hints_test.go`
- Modify: `internal/web/engines_service.go`, `internal/web/omlx.go`, `templates/engines.html`,
  `static/gateway42.css`
- Test: also `internal/web/engines_service_test.go`

**Interfaces:**
- Produces:

```go
type LogGroup struct {
	Level                              int
	Name, Logger, First, Last, Example string
	Count                              int
}
func GroupLog(entries []LogEntry, minLevel int) []LogGroup // most frequent first, then newest
func (g LogGroup) Hint() string                            // "" when not recognised

// errorHint is what to do about an engine's error, "" when it is not recognised.
func errorHint(msg string) string
```
- `GET …/service/log?group=1` answers groups instead of lines; `LogView` gains `Grouped bool` and
  `Groups []GroupRow` (count, span, level, logger, example, hint).

`GroupLog` and `Hint` port `logtail/group.go`; `errorHint` ports the rules "out of memory", "context
length", "model not found", "unreachable", "timeout" and "server error" of `ui/hints.go` in that
order, reworded for gateway42. `omlxErrMessage` appends the hint as a second sentence, except where
the message already says what to do ("unload", the rejected key).

- [ ] **Step 1: Write the failing tests**
  - Port `group_test.go` and the matching cases of `hints_test.go`, including "a 401 inside a longer
    number is not a 401" and "a dial timeout is unreachable, not slow".
  - `TestLogGroupsAreMasked`: two lines that differ only in a key form one group and no key is shown.
  - `TestServiceLogGrouped`: `?group=1&level=warning` shows "80 ×", the span and the hint; the level
    list still counts entries.
  - `TestFailedLoadCarriesAHint`: oMLX answers 500 "ran out of GPU memory"; the row shows the hint once.
  - `TestUnknownErrorGetsNoHint`.
- [ ] **Step 2:** `go test ./internal/host ./internal/web -run 'Group|Hint'`. Expected: FAIL, undefined `GroupLog`.
- [ ] **Step 3:** Implement. Beside Follow a toggle button "Repeated problems" (`aria-pressed`);
  turning it on sets the level to "Warnings and up", turning it off restores the level from before.
- [ ] **Step 4:** Same command. Expected: PASS. Then `go test ./...`. Expected: PASS.
- [ ] **Step 5:** Commit `feat(logs): repeated problems grouped, and errors that say what to do`.

### Task 8: Documentation, and a walk through the real pages

**Files:**
- Modify: `README.md`, `templates/help.html`,
  `docs/superpowers/specs/2026-12-17-omlx-manager-into-gateway42-design.md`

- [ ] **Step 1:** README and Help: the disk space view, the load preview, the stop confirmation, "Why is
  it slow?", repeated problems, Splash. The test table gets the new files.
- [ ] **Step 2:** Spec: status "phase 2 built", the six corrections above in their sections, and the
  parity row "Service: start from nothing" to "Dropped: the Homebrew service covers the box".
- [ ] **Step 3:** Walk through with a throwaway gateway (own port, scratch database) against a fake oMLX
  whose answers copy 0.8.6's field names, behind a proxy that refuses every service POST. At 1280 and
  390 px wide: each new card with data, with an older oMLX, and with oMLX down; the Stop confirmation
  opened and cancelled; keyboard reach of every new control.
- [ ] **Step 4:** `gofmt -l .`, `go vet ./...`, `golangci-lint run`, `go test -race ./... -count=1`.
  Expected: no output, no output, `0 issues.`, every package ok.
- [ ] **Step 5:** Commit `docs: the oMLX gaps are closed`.

Not covered by any of this, and to be said in the closing message: Stop, Start and Restart against a
real oMLX, and Splash's panel against a real Splash.
