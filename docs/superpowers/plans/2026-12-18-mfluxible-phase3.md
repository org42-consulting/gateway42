# mfluxible (phase 3) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The image engine gets the pages oMLX has: what it is running, its renders, its service
(start, stop, restart, also when it is down, and a first start that takes half an hour), its log,
and a switch between the image models already on the Mac.

**Architecture:** A per-kind description in `internal/engine` (label, tabs, how it is read, its
service) replaces the `OMLX` booleans. `internal/host` runs any kind's launchd service from a
`ServiceSpec`. `internal/omlx` gains a reader for mfluxible's `/health`. A new `internal/mflux`
package reads mfluxible's setup on disk and changes its model line. Long service actions run as a
background job per engine, so a 30-minute start never holds a request. Renders are counted from
`request_logs`. No new tables.

**Tech Stack:** Go, `html/template`, SQLite (`internal/store`), gorilla/mux; no new dependencies
(no TOML library: mfluxible's file is flat), no front-end libraries.

**Spec:** `docs/superpowers/specs/2026-12-17-omlx-manager-into-gateway42-design.md` (sections
"Phase 3: mfluxible", "Anti-goals", "Constraints", "Testing").

## What mfluxible's source settles

Read on 2026-12-18 in mfluxible 0.9.3 as the installer puts it in `~/mfluxible-env`, and on this
Mac's own setup (files only; port 8420 was not contacted). Task 9 writes these into the spec.

1. **On disk is a saved folder, not the Hugging Face cache.** mfluxible quantizes a model once and
   saves it as `<model_dir>/<key>-q<bits>/`, with `transformer/model.safetensors.index.json` as
   the marker it checks itself (`engine.py`, `_saved_model_dir`). `<model_dir>` is
   `MFLUXIBLE_MODEL_DIR` (`model_dir` in the file), else `$XDG_CACHE_HOME/mfluxible`, else
   `~/.cache/mfluxible`; `<bits>` is `quantize` or `full`. With that folder present a start loads
   without downloading. A LoRA adds a hash to the folder name (`-lora-<sha>`), which gateway42 does
   not compute: with `lora_paths` set, no switch is offered.
2. **What mfluxible supports** is `/health`'s `available` (every key in its table). The model it
   runs is `model.name`. `/v1/models` lists only that one model.
3. **Switching changes the model's name in the gateway's model list** (`flux2-klein-4b` becomes
   `flux2-klein-9b`). gateway42 has no model aliases. An app that asks for the old name gets
   "model not found" until it uses the new one. The confirmation says so. (Chat42 picks image models
   from that list by name; it does not recognise the `krea-*` keys as image models.)
4. **The real environment beats the file.** A variable in the launchd agent's
   `EnvironmentVariables` wins over `config.toml` (`config.py`). If the agent sets
   `MFLUXIBLE_MODEL`, changing the file does nothing, so no switch is offered. If it sets
   `MFLUXIBLE_CONFIG`, that file is the one read and changed; `none` means no file is used.
5. **mfluxible's log has no timestamps.** It is uvicorn's `INFO:     message`, and nine lines in ten
   are status checks (`GET /health`, `/v1/models`, `/metrics` from 127.0.0.1), most of them
   gateway42's own. The reader for this kind asks only `/health`, which cuts its own lines by two
   thirds.
6. **The installer's agent has `RunAtLoad` and `KeepAlive`**: a crash restarts it at once, and after
   `bootout` it comes back at the next login.
7. **The kind carries no install template or binary paths.** The spec lists them; they served
   "start from nothing", which phase 2 dropped.

## Global Constraints

- A figure mfluxible did not report is left out or reads "not available"; never a zero or a guess.
- Every field read from mfluxible is optional; `quantize` may be a number (0.9.x) or a string.
- Switching the image model never starts a download and never points `config.toml` at a model that
  is not on disk. The backup is written first; when it fails, nothing is changed or restarted.
- gateway42 writes only `config.toml` (and its backup `config.toml.bak-YYYYMMDD-HHMMSS`, as the
  installer names it) and never deletes a backup.
- Stop, restart and a model switch always confirm; Start never does.
- Routing does not change: `/v1/models` and the `/v1/images/generations` passthrough answer the same
  before and after recognition.
- The installer contract of phase 1 stays: `/admin/engines/manage`, `/admin/engines/add`,
  `/admin/engine-settings` with `engine_type`, `engine_name`, `base_url`, `api_key`.
- Templates carry no inline styles or inline event handlers beyond the ones already there.
- Copy is English, for an office admin; engine terms only as evidence.
- Sizes use the existing `bytes` helper. Times use the existing `when`/`dur` helpers.
- Host tools only through `host.Runner`; files under a home folder the Server is given (a temp
  folder in tests). No test and no manual check contacts port 4200, 8000 or 8420, or runs `brew`,
  `launchctl` or `plutil` for real.
- Before every commit: `gofmt -l .` empty, `go vet ./...`, `go test ./...`, `golangci-lint run ./...`.

## Review Focus

- **A hand-edited `config.toml`**: the model line with an inline comment, single quotes or odd
  spacing, an `[env]` table below it, no model line at all. Only the top-level model value changes;
  anything gateway42 cannot read means no switch and nothing written. Test in Task 8:
  `TestSwitchModelChangesOnlyTheModelLine`.
- **The launchd agent's environment** sets `MFLUXIBLE_MODEL`, `MFLUXIBLE_CONFIG`,
  `MFLUXIBLE_MODEL_DIR` or `XDG_CACHE_HOME`. The switch is refused or follows those paths. Test in
  Task 8: `TestSetupFollowsTheAgentEnvironment`.
- **A switch whose model does not start**: under `KeepAlive` the process crash-loops and looks
  running half the time. The job counts launchd's runs, puts the old `config.toml` back and restarts.
  Test in Task 8: `TestSwitchThatDoesNotStartPutsTheOldModelBack`.
- **An older or partial `/health`**: `quantize` as "4bit", no `vlm`, `memory` null, nothing loaded
  yet. Nothing reads 0. Test in Task 2: `TestImageSnapshotWithMissingNumbers`.
- **A look-alike or remote engine**: MTPLX's `/health` has `model` as a string; a remote mfluxible
  is not on this Mac; an admin who set it back to OpenAI-compatible meant it. None is switched.
  Tests in Task 3: `TestRecognitionSwitchesOnlyALocalMfluxible`, `TestRecognitionHappensOnce`.

---

## File map

| File | Responsibility |
|---|---|
| `internal/engine/kinds.go` (new) | `Kind`, `KindOf`, `Kinds`, `TypeMfluxible` |
| `internal/host/service.go` | `ServiceSpec`; `Probe` and `Commands` for any kind; launchd runs |
| `internal/host/logtail.go` | uvicorn's line shape; quiet lines left out |
| `internal/omlx/image.go` (new) | `ImageSnapshot`, `LooksLikeImageHealth`, `ImageInfo` |
| `internal/omlx/cache.go`, `compat.go`, `types.go` | Reader chosen by kind; look-alike marked |
| `internal/monitor/recognize.go` (new), `sources.go`, `monitor.go` | Recognition; per-kind probes; starting |
| `internal/alert/alert.go` | `CriticalWhenDown`, `KeyEngineStarting` |
| `internal/store/renders.go` (new) | `RenderStats`, `RenderDays`, `RenderClients` |
| `internal/store/monitor.go` | `AddTimelineNote` |
| `internal/mflux/setup.go` (new) | `ReadSetup`, `AgentEnv`, `OnDisk`, `SwitchModel`, `Restore` |
| `internal/web/jobs.go` (new) | Background service jobs: long starts and model switches |
| `internal/web/image_models.go` (new) | mfluxible's Models tab and the switch |
| `internal/web/engines_*.go`, `stopcost.go`, `dailycheck.go`, `handlers.go`, `server.go` | Wiring |
| `templates/engines.html`, `dashboard.html`, `help.html`, `static/gateway42.css` | Pages |
| `ai-in-a-box/scripts/install-gateway42.sh` | Posts `mfluxible` when the form offers it |

---

### Task 1: Engine kinds

**Files:**
- Create: `internal/engine/kinds.go`, `internal/engine/kinds_test.go`
- Modify: `internal/engine/engine.go` (`NewEngine`), `internal/web/engines_page.go`,
  `internal/web/handlers.go` (`engineFormFields`), `internal/web/engines_header.go`,
  `internal/web/engines_service.go` (`serviceTarget`), `internal/web/dailycheck.go`,
  `internal/web/slow.go`, `internal/monitor/sources.go`, `internal/monitor/monitor.go`,
  `internal/alert/alert.go`, `templates/engines.html` (`engine-form`)
- Test: `internal/web/engines_page_test.go`, `internal/web/engines_manage_test.go`,
  `internal/alert/alert_test.go`

**Interfaces:**
- Produces:

```go
const TypeMfluxible = "mfluxible"

// Kind is what gateway42 knows about one type of engine.
type Kind struct {
	Type, Label      string            // "mfluxible", "mfluxible (images)"
	Tabs             []string          // tabs besides "config" when it has an adapter
	Reader           string            // ReaderOMLX, ReaderImage or ReaderCompat
	CriticalWhenDown bool              // the chat engine: not answering is critical at once
	Service          *host.ServiceSpec // nil: gateway42 does not run it
}
func KindOf(t string) Kind // an unknown type reads as OpenAI-compatible
func Kinds() []Kind        // omlx, mfluxible, openai_compat: the Type select's order
```
- Kinds: `omlx` ("oMLX"; overview, models, usage, service; `ReaderOMLX`; critical; oMLX's spec),
  `mfluxible` ("mfluxible (images)"; overview, models, usage, service; `ReaderImage`; the spec of
  Task 4), `openai_compat` ("OpenAI-compatible"; overview; `ReaderCompat`; no service). Task 1
  gives mfluxible `ReaderCompat` and only the overview tab; Tasks 2, 4, 6–8 switch the rest on.
- `EngineItem` drops `OMLX` for `Kind engine.Kind`; `HasTab` reads `Kind.Tabs`, and "service" also
  needs `Local`. The header and `serviceTarget` show and act on a service when `Kind.Service != nil`
  and the engine is local. `alert.Engine.IsOMLX` becomes `CriticalWhenDown`.
- The adapter's `Type()` stays `openai_compat` for every kind but oMLX (metrics labels and request
  log rows do not change). `IsOMLX` and `OMLXEngine` stay as they are.

- [ ] **Step 1: Write the failing tests**
  - `TestKinds` (table): each kind's label, tabs, reader, critical, and whether it has a service;
    `KindOf("ollama")` reads as OpenAI-compatible.
  - `TestEngineFormTakesMfluxible`: posting `engine_type=mfluxible` saves the engine with that type;
    `engine_type=ollama` still answers "Invalid engine type".
  - `TestAddFormOffersMfluxible`: `/admin/engines/add` has `<option value="mfluxible">` labelled
    "mfluxible (images)".
  - `TestHasTabFollowsTheKind`: oMLX keeps its four tabs; OpenAI-compatible has overview and
    settings; a remote oMLX has no service tab.
  - `TestRoutingIgnoresTheKind`: the same engine as `openai_compat` and as `mfluxible` routes
    `flux2-klein-4b` and an image passthrough to the same adapter.
  - `TestImageEngineDownIsAWarning` in `alert_test.go`: `CriticalWhenDown` false gives a warning,
    critical only past `EngineCritAfterHours`.
- [ ] **Step 2:** `go test ./internal/engine ./internal/web ./internal/alert -run 'Kinds|Mfluxible|FollowsTheKind|IgnoresTheKind|DownIsAWarning'`. Expected: FAIL, undefined `TypeMfluxible`.
- [ ] **Step 3:** Implement. Every `c.Type == engine.TypeOMLX` used to decide a page, a tab, a
  probe or an alert reads the kind instead; oMLX-only admin calls (`OMLXEngine`, Models and Usage
  handlers for oMLX) keep testing for oMLX. The Type select is built from `Kinds()`.
- [ ] **Step 4:** Same command. Expected: PASS. Then `go test ./...`. Expected: PASS (the
  installer-contract tests of phase 1 unchanged).
- [ ] **Step 5:** Commit `feat(engines): a kind per engine type, and mfluxible as one`.

### Task 2: Reading mfluxible

**Files:**
- Create: `internal/omlx/image.go`, `internal/omlx/image_test.go`
- Modify: `internal/omlx/types.go` (`Overview.Image`), `internal/omlx/cache.go`,
  `internal/omlx/compat.go`, `internal/engine/kinds.go` (mfluxible's reader),
  `internal/monitor/sources.go` (`fromOverview`), `internal/monitor/monitor.go`
  (`EngineReading.ImageModel`), `internal/web/dailycheck.go` (`engineCard`). This task switches
  mfluxible's kind to `ReaderImage`.
- Test: `internal/monitor/sources_test.go`, `internal/web/dailycheck_test.go`

**Interfaces:**
- Produces:

```go
const KindImage = "mfluxible" // Overview.Kind of ImageSnapshot

// ImageInfo is mfluxible's /health. Missing numbers stay nil.
type ImageInfo struct {
	Version     string
	ModelLoaded bool
	Available   []string     // every model mfluxible supports
	Model       *ImageModel  // what it runs; nil when not reported
	VLM         *ImageVLM    // the vision worker; nil when not reported
	Memory      *ImageMemory // Active, Cache, Peak *int64
}
// ImageModel: Name, Label, Repo, Quantize string (a number as "4"), DefaultSteps *int, and the
// Supports* *bool fields of omlx-manager's client/image.go.
func (m *ImageModel) Title() string // Label, else Name

// ImageSnapshot reads mfluxible: GET /health only.
func ImageSnapshot(ctx context.Context, id int, name string, a *engine.OpenAICompatAdapter) Overview

// LooksLikeImageHealth: a JSON object with a boolean model_loaded, a model
// object carrying quantize or supports_guidance, and a memory object.
func LooksLikeImageHealth(body []byte) bool
```
- `ImageSnapshot`: 2xx and readable sets `StateRunning`, `Image`, `Version`, `Models` (one
  `LoadedModel` with the model's name when `model_loaded`), `MemUsed` = active + cache when both are
  known; 401/403 is `StateAuth`; anything else `StateDown`. One check row for `/health`.
- `CompatSnapshot` sets `o.Server = "mfluxible"` when `LooksLikeImageHealth` (Task 3 reads it).
- Monitor reading of an image overview: `Models` 1 or 0, `MemUsed` as above, `MemCeiling` -1,
  `ImageModel` the title. The dashboard card: `Running · FLUX.2-klein-4B`, or `Running · loading
  the model` when nothing is loaded yet.

- [ ] **Step 1: Write the failing tests**
  - `TestImageSnapshot`: a fake `/health` of 0.9.3 (`quantize: 4`) fills every field; only
    `/health` is asked.
  - `TestImageSnapshotWithMissingNumbers`: `quantize: "4bit"`, no `vlm`, `memory` null, nulls in
    the model block: `Memory` nil, `MemUsed` negative, no supports listed, nothing reads 0.
  - `TestLooksLikeImageHealth` (table): mfluxible yes; MTPLX's `/health` (string `model`), oMLX's
    `/health`, `{}`, a JSON list, not JSON: no.
  - `TestCacheReadsByKind`: an engine of kind mfluxible is read with `ImageSnapshot`.
  - `TestImageReading` in `sources_test.go` and `TestImageEngineCard` in `dailycheck_test.go`.
- [ ] **Step 2:** `go test ./internal/omlx ./internal/monitor ./internal/web -run 'ImageSnapshot|LooksLike|ReadsByKind|ImageReading|ImageEngineCard'`. Expected: FAIL, undefined `ImageSnapshot`.
- [ ] **Step 3:** Implement; the quantize parse is ported from omlx-manager's `ImageModel.UnmarshalJSON`.
- [ ] **Step 4:** Same command. Expected: PASS. Then `go test ./...`. Expected: PASS.
- [ ] **Step 5:** Commit `feat(omlx): read mfluxible's health`.

### Task 3: Recognition

**Files:**
- Create: `internal/monitor/recognize.go`, `internal/monitor/recognize_test.go`
- Modify: `internal/store/monitor.go` (`AddTimelineNote`), `internal/monitor/sources.go`, the
  `main.go` wiring if `NewSources` gains a parameter
- Test: `internal/store/monitor_test.go`

**Interfaces:**
- Consumes: `Overview.Server == "mfluxible"` (Task 2), `engine.TypeMfluxible` (Task 1).
- Produces:

```go
// recognize switches a local openai_compat engine that answered like mfluxible
// to the mfluxible kind, once per engine.
func recognize(reg *engine.Registry, st *store.Store, c engine.Config, o omlx.Overview, now time.Time) (bool, error)

// AddTimelineNote adds a line to the timeline: an info event that starts and
// ends at once.
func (s *Store) AddTimelineNote(key, subject, text string, at time.Time) error
```
- Rules: only `openai_compat`, only `host.IsLocalURL`, only when the engine's ID is not in the
  setting `engines_recognized` (a JSON list of IDs). Then: `reg.Save` with the type changed,
  the ID added to the setting, `slog.Info("engine recognised", "engine", id, "kind", "mfluxible")`,
  and the note `gateway42 recognised mfluxible as the image engine (it was saved as
  OpenAI-compatible)`, key `engine_recognised`, subject the engine's. An admin who sets the type
  back is not overruled.
- Called from `NewSources`' `ReadEngine` after a read; an error is logged and the reading stands.

- [ ] **Step 1: Write the failing tests**
  - `TestRecognitionSwitchesOnlyALocalMfluxible` (table): local mfluxible switched; remote mfluxible,
    local MTPLX, local oMLX typed as OpenAI-compatible: not.
  - `TestRecognitionHappensOnce`: switched, set back to `openai_compat` by hand, read again: stays.
  - `TestRecognitionLeavesRoutingAlone`: `RouteModel("flux2-klein-4b")` and the image passthrough
    reach the same engine before and after.
  - `TestRecognitionNotesTheTimeline`: one closed info event with the text above.
  - `TestAddTimelineNote` in the store.
- [ ] **Step 2:** `go test ./internal/monitor ./internal/store -run 'Recognition|TimelineNote'`. Expected: FAIL, undefined `recognize`.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Same command. Expected: PASS. Then `go test ./...`. Expected: PASS.
- [ ] **Step 5:** Commit `feat(monitor): recognise mfluxible saved as OpenAI-compatible`.

### Task 4: mfluxible's service and log

**Files:**
- Modify: `internal/host/service.go`, `internal/host/logtail.go`, `internal/engine/kinds.go`,
  `internal/web/engines_service.go`, `internal/web/stopcost.go`, `internal/monitor/sources.go`,
  `internal/web/server.go` (`Options.Home`: the home folder `~` means, default the user's),
  `templates/engines.html` (`service-status`, `service-log`)
- Test: `internal/host/service_test.go`, `internal/host/logtail_test.go`,
  `internal/web/engines_service_test.go`, `internal/web/stopcost_test.go`

**Interfaces:**
- Produces:

```go
// ServiceSpec is how one kind of engine is run on this Mac.
type ServiceSpec struct {
	Name        string         // "oMLX", "mfluxible": how the copy names it
	BrewFormula string         // "omlx"; "" = no Homebrew service
	Agents      []string       // user LaunchAgent labels, preferred first
	LogPath     string         // when launchd does not name one; "~" is the home folder
	StartWait   time.Duration  // how long a start may take; 0 = the action's own wait
	Quiet       *regexp.Regexp // log lines left out of the view; nil = none
}
var OMLXService, MfluxibleService ServiceSpec

func Probe(ctx context.Context, r Runner, spec ServiceSpec, port int) Service
```
- oMLX: formula `omlx`, agents `com.omlx.serve`, no `StartWait`, no quiet lines (behaviour as
  today). mfluxible: no formula, agents `nl.org42.mfluxible`, `com.mfluxible.serve`, log
  `~/Library/Logs/mfluxible.log`, `StartWait` 30 min, quiet
  `^INFO:\s+127\.0\.0\.1:\d+ - "GET /(health|v1/models|metrics) HTTP/[0-9.]+" (200|404)`.
- `Service` keeps `Brew` and `Agent` (the first agent label found: loaded, else installed) and adds
  `Extra []Supervisor` (other labels found). `Conflict` is more than one loaded; `Active` and
  `ForeignPort` look at all. `Supervisor` gains `Formula` (Commands' brew line uses it) and `Runs`,
  `LastExit` from `launchctl print` (`runs = N`, `last exit code = N`; -1 when absent).
- `parseLog` also takes `^(DEBUG|INFO|WARNING|ERROR|CRITICAL):\s+(.*)$` as an entry without a time.
  The log view drops quiet lines before levels and groups, and says `412 status checks left out.`
- `stopCost` for an image overview: `Image requests fail until mfluxible is started again. A render
  that is running now fails.` / `FLUX.2-klein-4B leaves memory (4.3 GB).` (no figure: no line) /
  the agent line of phase 2 / restart: `It starts again by itself. Images work again once the model
  has loaded.` Not answering: `mfluxible does not answer, so what it is doing now is not known.`
- Every service message names `spec.Name` instead of "oMLX".

- [ ] **Step 1: Write the failing tests**
  - `TestProbeMfluxible`: a fake runner with `nl.org42.mfluxible` loaded and running, no brew
    asked; `Active` is that agent with its log path, runs and last exit code.
  - `TestProbeTwoMfluxibleAgents`: both labels loaded is a `Conflict`.
  - `TestProbeOMLXUnchanged`: the phase 2 probe tests pass with `OMLXService`.
  - `TestMfluxibleStopWaitsForLaunchd`: stop boots out `gui/<uid>/nl.org42.mfluxible` and waits
    until `launchctl print` no longer finds it; restart and start never bootstrap before that.
  - `TestParseUvicornLog` and `TestQuietLinesLeftOut`: access lines of 127.0.0.1 for the three
    paths are left out and counted; a `POST /v1/images/generations` line and an `ERROR:` line stay.
  - `TestStopCostOfImages` (table) over the copy above.
- [ ] **Step 2:** `go test ./internal/host ./internal/web -run 'Mfluxible|OMLXUnchanged|Uvicorn|Quiet|OfImages'`. Expected: FAIL, `Probe` takes no spec.
- [ ] **Step 3:** Implement; switch mfluxible's kind to its tabs "overview" and "service" and its
  spec. The monitor's supervisor probe uses the kind's spec.
- [ ] **Step 4:** Same command. Expected: PASS. Then `go test ./...`. Expected: PASS.
- [ ] **Step 5:** Commit `feat(service): run mfluxible's launchd agent and read its log`.

### Task 5: Long starts

**Files:**
- Create: `internal/web/jobs.go`, `internal/web/jobs_test.go`
- Modify: `internal/web/engines_service.go` (`handleServiceAction`, `serviceView`),
  `internal/web/engines_header.go`, `internal/web/dailycheck.go`, `internal/monitor/monitor.go`,
  `internal/alert/alert.go`, `templates/engines.html` (`engine-head`), `templates/dashboard.html`
- Test: `internal/alert/alert_test.go`, `internal/web/dailycheck_test.go`

**Interfaces:**
- Produces:

```go
// serviceJob is a service action that outlives its request.
type serviceJob struct {
	Verb, Model, Previous string // Model and Previous: a model switch (Task 8)
	Since                 time.Time
	State                 string // "running", "done" or "failed"
	Message               string
}
// startJob watches a start or restart in the background until the engine
// answers, its process exits, or spec.StartWait passes.
func (ws *Server) startJob(id int, a *engine.OpenAICompatAdapter, spec host.ServiceSpec, sup host.Supervisor, job *serviceJob)

func (m *Monitor) RecordStarting(engineID int, until time.Time)
func (m *Monitor) ClearStarting(engineID int)
```
- `alert.Engine` gains `StartingSince, StartingUntil time.Time`; key `KeyEngineStarting =
  "engine_starting"`.
- When `spec.StartWait` is longer than `svcWait` and the engine does not answer within `svcWait`,
  the action answers OK with `mfluxible is starting. A first start downloads and prepares the image
  model, which can take up to 30 minutes. This page says when it answers.` and hands over to a job.
  Otherwise nothing changes (oMLX keeps today's synchronous wait).
- The process exited when launchd's `runs` rose above the count seen after the command, or the agent
  is not running with a non-zero `last exit code`: `mfluxible stopped while starting (exit code 1).
  Its log below says why.` Past `StartWait`: `mfluxible did not answer within 30 minutes. Its log
  below says why.`
- One job per engine; another action on that engine meanwhile answers 409 `mfluxible is still
  starting`. The host-wide busy flag covers only the launchctl call, so oMLX stays usable.
- The header shows `Starting… since 10:02` while a job runs and the job's message for a minute
  after. The dashboard card reads `Starting since 10:02`; the alert `engine_starting` (warning)
  `mfluxible is starting (since 10:02)` replaces "not answering" until `until` passes or it runs.
  Starting is kept in memory (a gateway42 restart forgets it; the normal rules then apply).

- [ ] **Step 1: Write the failing tests**
  - `TestLongStartBecomesAJob`: with `StartWait` 2 s, `svcWait` 50 ms and a fake that answers after
    300 ms, the action answers with the starting message; the job ends `done`.
  - `TestStartJobFailsWhenTheProcessExits`: runs 1 then 2 while `/health` never answers: `failed`
    with the exit code.
  - `TestStartJobGivesUp`: never answers, process stays: `failed` after `StartWait`.
  - `TestOtherActionsWaitForTheJob`: a second action on that engine is 409; one on another engine
    is not.
  - `TestOMLXStartStaysSynchronous`: the phase 2 service tests pass unchanged.
  - `TestStartingIsNotAnOutage` in `alert_test.go`; `TestStartingCard` in `dailycheck_test.go`.
- [ ] **Step 2:** `go test ./internal/web ./internal/alert -run 'LongStart|StartJob|WaitForTheJob|StaysSynchronous|Starting'`. Expected: FAIL, undefined `startJob`.
- [ ] **Step 3:** Implement. The job runs on `context.Background()` bounded by `StartWait` plus a
  minute, ticking at `svcTick`, and ends by `monitor.ClearStarting` and `monitor.Refresh`.
- [ ] **Step 4:** Same command. Expected: PASS. Then `go test ./...`. Expected: PASS.
- [ ] **Step 5:** Commit `feat(service): a first start may take half an hour`.

### Task 6: mfluxible's Overview

**Files:**
- Create: `internal/store/renders.go`
- Modify: `internal/web/slow.go` (`OverviewView`, `overviewView`), `templates/engines.html`
  (`engine-overview` gains an `image-overview` block), `static/gateway42.css`
- Test: `internal/store/renders_test.go`, `internal/web/engines_page_test.go`

**Interfaces:**
- Produces:

```go
// RenderStats is what the request log says about one engine's renders since a time.
type RenderStats struct {
	Renders, Failed int64
	AvgMS           int64 // over renders that succeeded; -1 when none did
}
func (s *Store) RenderStats(engineName string, since time.Time) (RenderStats, error)
```
- A render is a `request_logs` row with path `/v1/images/generations` and that engine name; failed is
  status 400 or above. "Today" starts at local midnight on the box, as `DayCounts` does.
- The page: `Running · mfluxible 0.9.3`; Image model: title, `4-bit`, `4 steps by default`, `Takes`
  a list of what it supports (guidance, negative prompt, an input image, a mask, LoRA, a preview)
  from the true ones only; `The model is still loading. A first start downloads it.` when
  `model_loaded` is false; Vision: on or off, the backend, worker attached, model loaded (only when
  reported); Memory: in use, cache, peak, each `not available` when missing; Renders today: `42
  renders, 1 failed, 9.8 s on average` (`No renders today.`).

- [ ] **Step 1: Write the failing tests**
  - `TestRenderStats`: rows for two engines, chat rows, a failed render, one from yesterday.
  - `TestImageOverviewPage`: the page shows the copy above from a fake mfluxible and seeded rows.
  - `TestImageOverviewWithMissingNumbers`: `not available` for null memory; no `0 B`.
- [ ] **Step 2:** `go test ./internal/store ./internal/web -run 'RenderStats|ImageOverview'`. Expected: FAIL, undefined `RenderStats`.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Same command. Expected: PASS. Then `go test ./...`. Expected: PASS.
- [ ] **Step 5:** Commit `feat(engines): mfluxible's Overview`.

### Task 7: Renders in the statistics

**Files:**
- Modify: `internal/store/renders.go`, `internal/web/usage.go` (or a new `image_usage.go`),
  `internal/engine/kinds.go` (mfluxible gets "usage"), `templates/engines.html` (`usage-tab`
  branches on the kind)
- Test: `internal/store/renders_test.go`, `internal/web/usage_test.go`

**Interfaces:**
- Produces:

```go
type RenderDay struct {
	Day             time.Time // local midnight
	Renders, Failed int64
	AvgMS           int64 // -1 when none succeeded
}
type RenderClient struct {
	Client          string // user_name; "" reads "unknown client"
	Renders, Failed int64
	AvgMS           int64
}
func (s *Store) RenderDays(engineName string, since time.Time, loc *time.Location) ([]RenderDay, error)
func (s *Store) RenderClients(engineName string, since time.Time) ([]RenderClient, error)
```
- The tab is titled `Renders through gateway42`, covers the last 30 days (the request log's
  retention), totals first, then a table per day (only days with renders, newest first) and per
  client (most renders first). Tables, no chart: the Usage page of phase 4 brings charts.

- [ ] **Step 1: Write the failing tests**
  - `TestRenderDays`: local days across a midnight in `Europe/Amsterdam`, a failed render, another
    engine's renders left out.
  - `TestRenderClients`: ordering, failures, an empty user name.
  - `TestImageUsageTab`: totals and both tables; `No renders in the last 30 days.` when empty.
- [ ] **Step 2:** `go test ./internal/store ./internal/web -run 'RenderDays|RenderClients|ImageUsage'`. Expected: FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Same command. Expected: PASS. Then `go test ./...`. Expected: PASS.
- [ ] **Step 5:** Commit `feat(engines): renders per day and per client`.

### Task 8: Switch the image model

**Files:**
- Create: `internal/mflux/setup.go`, `internal/mflux/setup_test.go`,
  `internal/web/image_models.go`, `internal/web/image_models_test.go`
- Modify: `internal/web/jobs.go`,
  `internal/engine/kinds.go` (mfluxible gets "models"), `templates/engines.html` (`models-tab`
  branches on the kind), `static/gateway42.css`

**Interfaces:**
- Produces:

```go
// Setup is what decides which image model mfluxible runs.
type Setup struct {
	ConfigPath string // the file mfluxible reads; "" = none
	Model      string // the top-level model value
	Quantize   string // as the saved folder names it: "4", "8" or "full"
	ModelDir   string // where saved models live
	LoRA       bool   // lora_paths set
	Blocked    string // why switching is not possible here; "" = it is
}
func ReadSetup(home string, env map[string]string) (Setup, error)
// AgentEnv reads the agent plist's EnvironmentVariables with
// `plutil -extract EnvironmentVariables json -o - <plist>`; none is an empty map.
func AgentEnv(ctx context.Context, r host.Runner, plist string) (map[string]string, error)
// OnDisk reports whether key's saved folder is complete, and its size.
func (s Setup) OnDisk(key string) (int64, bool)
// SwitchModel backs the file up, then rewrites only the model value, atomically, keeping its mode.
func SwitchModel(path, key string, now time.Time) (backup string, err error)
// Restore puts a backup back in place of path.
func Restore(path, backup string) error
```
- `Blocked` copy: the agent sets `MFLUXIBLE_MODEL` → `The launchd agent sets MFLUXIBLE_MODEL, so
  config.toml does not decide the model. Org42 can change it.`; `MFLUXIBLE_CONFIG=none` or no
  file → `mfluxible reads no config.toml here.`; a LoRA → `mfluxible bakes a LoRA into its saved
  models here, so gateway42 cannot tell which are on this Mac.`; no top-level model line, or a line
  it cannot read → `config.toml has no model line gateway42 can read.` Env values win over the file
  (`MFLUXIBLE_QUANTIZE`, `MFLUXIBLE_MODEL_DIR`, `XDG_CACHE_HOME`, `XDG_CONFIG_HOME`); `~` expands
  to `home`.
- The Models tab lists every key in `available`: the running one marked `Running now`; on disk:
  its size and a Switch button; else `Not on this Mac`. Below: `Downloading image models is Org42's
  job.` When `Blocked`, only the running model and the reason.
- The confirmation (built server-side like the stop cost): `Images are unavailable for a few minutes
  while mfluxible restarts with flux2-klein-9b.` / `Its name in the model list changes from
  flux2-klein-4b to flux2-klein-9b. Apps that ask for the old name get "model not found" until they
  use the new one.` / fit, from the monitor's latest host reading: `It needs about 8.6 GB; about 30
  GB is free once FLUX.2-klein-4B leaves memory.` or `It needs about 8.6 GB, but only about 5 GB is
  free once FLUX.2-klein-4B leaves memory. Other models or macOS may have to give up memory, and
  images may fail.` (then the button reads `Switch anyway`), or `Whether it fits is not known.`
- `POST /admin/engines/{id}/image-model` (`model`, `_csrf`): local mfluxible with an agent only;
  checks again that the key is in `available`, on disk and not running; `SwitchModel`; restart the
  agent; a job (Task 5) with `Model`/`Previous` that is done when `/health` reports the new name
  with `model_loaded`, within 10 minutes. On failure (process exits, `/health` reports another
  model, or time) it calls `Restore`, restarts the agent, and its message says `flux2-klein-9b did
  not start, so gateway42 put flux2-klein-4b back and restarted mfluxible.` Logged with `slog`.

- [ ] **Step 1: Write the failing tests**
  - `TestReadSetup` (table) over the installer's file and the cases of `Blocked`.
  - `TestSetupFollowsTheAgentEnvironment`: each variable above changes the path or blocks.
  - `TestOnDisk`: a complete folder with its size; one without the marker; `full` without quantize.
  - `TestSwitchModelChangesOnlyTheModelLine` (table): `model = "a"  # note`, `model='a'`,
    `  model   =   "a"`, an `[env]` table with `MODEL = "x"` below; bytes elsewhere unchanged, mode
    kept, backup equal to the old file.
  - `TestSwitchModelBacksUpFirst`: an unwritable folder for the backup leaves the file untouched and
    returns an error; the handler then runs no `launchctl` and answers `gateway42 could not back up
    config.toml, so nothing was changed.`
  - `TestSwitchRefusesAModelNotOnDisk` and `TestSwitchRefusesWhenBlocked`: 409, file untouched, no
    `launchctl`.
  - `TestSwitchThatStarts`: the fake reports the new model; the job ends `done`, the backup exists.
  - `TestSwitchThatDoesNotStartPutsTheOldModelBack`: runs rise, `/health` never shows the new model:
    the file is the old one again, the agent was restarted twice, the message as above.
  - `TestImageModelsTab` and `TestSwitchConfirmation` (fits, does not fit, unknown).
- [ ] **Step 2:** `go test ./internal/mflux ./internal/web -run 'Setup|OnDisk|SwitchModel|Switch|ImageModels'`. Expected: FAIL, package `mflux` missing.
- [ ] **Step 3:** Implement. The reader takes top-level `key = value` lines until the first `[table]`,
  values in double or single quotes, bare numbers or words, a trailing `# comment` outside quotes.
- [ ] **Step 4:** Same command. Expected: PASS. Then `go test ./...`. Expected: PASS.
- [ ] **Step 5:** Commit `feat(engines): switch mfluxible between the image models on this Mac`.

### Task 9: Installer, documentation, and a walk through the pages

**Files:**
- Modify: `/Users/org42/git/ai-in-a-box/scripts/install-gateway42.sh` (on a branch
  `gateway42-mfluxible-kind` in that repo), `README.md`, `templates/help.html`, the spec
- Throwaway: a walk-through server like phase 2's (`internal/web/walk_test.go`, build tag `walk`,
  deleted before the commit) with a fake mfluxible and a fake Mac

- [ ] **Step 1:** Installer: before adding mfluxible, read the add form once; post
  `engine_type=mfluxible` when it has `value="mfluxible"`, else `openai_compat`. Update the header
  comment. Run `bash -n scripts/install-gateway42.sh`. Expected: no output. (`shellcheck` is not
  installed on this Mac; say so rather than install it.) Commit in that repo, in Dutch, as its
  history does: `install-gateway42.sh: mfluxible als eigen engine-soort als Gateway42 die kent`.
- [ ] **Step 2:** README (Engines: the mfluxible pages, recognition, the switch and what it costs,
  where the backup goes), Help, and the spec's phase 3 as built with "What mfluxible's source
  settles".
- [ ] **Step 3:** Walk through at 1280 and 390 px, light and dark: the Type select, recognition on
  the timeline, Overview with and without a model loaded, Renders, Models with a model not on disk,
  the switch confirmation (fits and not), a switch that starts and one that is put back, Stop and
  Start with the 30-minute message, the log with status checks left out, the dashboard card while
  starting. Fix what it shows; layout fixes are checked in the browser.
- [ ] **Step 4:** `gofmt -l .`, `go vet ./...`, `golangci-lint run ./...`, `go test -race ./... -count=1`. Expected: clean, all ok.
- [ ] **Step 5:** Commit `docs: mfluxible is managed from the page` (and fixes from the walk, separately).
