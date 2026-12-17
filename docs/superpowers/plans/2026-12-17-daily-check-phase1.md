# The daily check (phase 1) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A background monitor in gateway42 that reads the engines and the Mac every 15 s, keeps a
history and an alert timeline, and feeds a daily-check dashboard, a System page and an Alerts card
in Settings.

**Architecture:** A new `internal/alert` package holds the rules (ported from omlx-manager). A new
`internal/monitor` package runs the tick: it reads through injected sources, evaluates the rules,
diffs them against the open alert events and writes samples and event changes in one transaction
through new `internal/store` methods. The web package reads the monitor's in-memory snapshot and
the store's history; it never probes an engine for these pages.

**Tech Stack:** Go, `html/template`, SQLite (existing `internal/store`), gorilla/mux; no new
dependencies, no front-end libraries.

**Spec:** `docs/superpowers/specs/2026-12-17-omlx-manager-into-gateway42-design.md` (sections
"Phase 1: the daily check", "Anti-goals", "Constraints", "Errors and states").

## Global Constraints

- Tick every 15 s by default: `GW42_MONITOR_INTERVAL` in seconds, minimum 5.
- Samples kept 7 days (`GW42_MONITOR_RETENTION_DAYS`); alert events kept 90 days (constant).
- Supervisors and quotas are read every fourth tick (`slowEvery = 4`), including the first.
- Default thresholds: memory warn 90 / critical 95 %, disk warn 95 %, engine down after 2 failed
  reads, stalled queue after 3 reads, engine critical after N hours = 0 (off), quota warn 90 %.
- A reading that could not be taken is negative in Go, `NULL` in SQLite, "not available" on the
  page, and **never raises or clears an alert**.
- oMLX down is critical at once; any other engine down is a warning that turns critical only past
  `engine_crit_after_hours` (when > 0). An engine stopped from the page is a warning
  "‹name› is stopped (by the admin, 15:04)", never "not answering".
- "Today" and the timeline use the box's local time (`time.Local`); quotas stay UTC days.
- Copy is English. No CDN, no JS library: charts are server-rendered inline SVG.
- Host tools only through `host.Runner`; tests never touch this Mac.
- Every admin POST carries the CSRF token (form field `_csrf` or header `X-CSRF-Token`); every
  state-changing action is logged with `slog`.
- The installer contract stays: `/admin/engines/manage`, the CSRF token on `/admin/engines/add`,
  `POST /admin/engine-settings` with `engine_type`, `engine_name`, `base_url`, `api_key`.
- Disk readings are for the volume holding the home folder (`os.UserHomeDir()`), where the box keeps
  `~/.omlx` and the Hugging Face cache. (Plan call; phase 2 may refine.)
- Correction to the spec: oMLX's `GenTPS` is an average since its start, so the System page charts
  generation speed from `request_logs` (per-request output tok/s), not from samples.

## Review Focus

- **The Mac sleeps or gateway42 pauses mid-run** (a tick arrives more than three intervals after
  the last): the timeline gets a gap line and open alerts close as "gateway42-stopped", not
  "cleared". Test in Task 3: `TestTickAfterSleepRecordsGapAndClosesOpenAlerts`.
- **An engine is removed while its alert is open**: the event closes as "engine-removed", and no
  new alert opens for it. Test in Task 3: `TestRemovedEngineClosesItsAlerts`.
- **The very first dashboard visit** (no last-visit setting): the timeline covers the last 24 hours
  and says so. Test in Task 5: `TestDailyCheckFirstVisitShowsLast24Hours`.
- **A partial host reading** (GPU or memory unknown): stored as NULL, charted as a break, shown as
  "not available", and an open memory alert stays open. Tests in Task 1
  (`TestSaveTickStoresUnknownAsNull`), Task 2 (`TestUnknownHostLeavesHostFamiliesUnknown`),
  Task 7 (`TestSystemPageShowsNotAvailable`, `TestLineChartBreaksAtUnknown`).
- **Nonsense in the Alerts form** (critical below warning, letters, 0 polls): refused with a
  flash naming the field, the stored thresholds unchanged. Test in Task 8:
  `TestAlertSettingsRejectsNonsense`.

---

## File map

| File | Responsibility |
|---|---|
| `internal/store/monitor.go` (new) | Tables, `SaveTick`, events, series, day counts, prune |
| `internal/store/db.go` | Three `CREATE TABLE` / index statements added to `createSchema` |
| `internal/alert/alert.go` (new) | Severity, thresholds, rules, `Evaluate`, `Stall` |
| `internal/monitor/monitor.go` (new) | `Monitor`, `Run`, `Tick`, `Latest`, admin stops, thresholds I/O |
| `internal/monitor/diff.go` (new) | Open events + rule result → `store.AlertDiff` |
| `internal/monitor/sources.go` (new) | Production sources over registry, oMLX cache, host, store |
| `internal/omlx/snapshot.go` | `Overview.TotalRequests` |
| `internal/config/config.go` | Two env settings |
| `main.go` | One shared `omlx.Cache`, the monitor started and stopped |
| `internal/web/server.go` | `Options.OMLX`, `Options.Monitor`, three routes |
| `internal/web/engines_service.go` | Record / clear the admin stop |
| `internal/web/dailycheck.go` (new) | `DailyCheck` built from monitor + store (pure) |
| `internal/web/handlers.go` | Dashboard handler uses the daily check; live fragment |
| `internal/web/pages.go` | `BaseData.OpenAlerts`, `system` page template |
| `internal/web/system.go` (new) | System page handler |
| `internal/web/svgchart.go` (new) | `lineChart` |
| `internal/web/alert_settings.go` (new) | Alerts card POST |
| `templates/dashboard.html`, `system.html` (new), `settings.html`, `base.html`, `engines.html` | Pages |
| `static/gateway42.css` | Styles for the above |
| Removed | `internal/web/dashboard_summary.go`, `omlx_tile.go`, their tests, `/admin/panel/engines` and `dashboard_engines_test.go`, the engine-status card, the Host & logs tab's "This Mac" card and `/admin/engines/{id}/service/host` |

---

### Task 1: Store — monitor tables and queries

**Files:**
- Create: `internal/store/monitor.go`, `internal/store/monitor_test.go`
- Modify: `internal/store/db.go` (the `stmts` list in `createSchema`, after `omlx_config_snapshots`)

**Interfaces:**
- Produces (package `store`):

```go
type HostSample struct {
	At                                   time.Time
	CPUPct, GPUPct                       float64 // negative = unknown
	MemUsed, MemTotal, DiskUsed, DiskTotal int64 // negative = unknown
	Thermal                              string  // "" = unknown
}
type EngineSample struct {
	At                   time.Time
	EngineID             int
	State                string // "running", "down", "auth", "stopped"; "" = unknown
	Active, Waiting      int    // negative = unknown
	TotalRequests        int64
	MemUsed, MemCeiling  int64
	Pressure             string
}
type AlertEvent struct {
	ID                         int64
	Key, Subject               string
	Severity, Peak             string // "info", "warning", "critical"
	Text                       string
	StartedAt, ClearedAt       time.Time // ClearedAt zero = open
	Ended                      string    // "" while open
}
const (
	EndedCleared        = "cleared"
	EndedGatewayStopped = "gateway42-stopped"
	EndedEngineRemoved  = "engine-removed"
)
type AlertDiff struct{ Opened, Updated, Closed []AlertEvent } // Updated/Closed matched by ID
type AlertQuery struct {
	From, To          time.Time
	Subject, Severity string // "" = any
	Limit             int
}
type HostPoint struct{ At time.Time; CPUPct, GPUPct, MemPct, DiskPct float64 } // -1 = unknown
type EnginePoint struct{ At time.Time; Active float64; MemUsed, MemCeiling int64; UpShare float64 }
type SpeedPoint struct{ At time.Time; OutTPS float64; Requests int }
type DayCounts struct{ Requests, Tokens, Renders int64; RendersEver bool }

func (s *Store) SaveTick(h *HostSample, es []EngineSample, d AlertDiff) error
func (s *Store) LastSampleAt() (time.Time, bool, error)
func (s *Store) OpenAlertEvents() ([]AlertEvent, error)
func (s *Store) AlertEvents(q AlertQuery) ([]AlertEvent, error) // Limit 0 = no limit
func (s *Store) HostSeries(since time.Time, bucket time.Duration) ([]HostPoint, error)
func (s *Store) EngineSeries(engineID int, since time.Time, bucket time.Duration) ([]EnginePoint, error)
func (s *Store) SpeedSeries(engineName string, since time.Time, bucket time.Duration) ([]SpeedPoint, error)
func (s *Store) CountsSince(since time.Time) (DayCounts, error)
func (s *Store) PruneMonitor(now time.Time, sampleDays, eventDays int) (int64, error)
```

Schema (sample and event times are **unix seconds, INTEGER**: cheap bucketing; plan call):
`host_samples(ts INTEGER NOT NULL, cpu_pct REAL, gpu_pct REAL, mem_used INTEGER, mem_total INTEGER,
disk_used INTEGER, disk_total INTEGER, thermal TEXT)` with index on `ts`;
`engine_samples(ts INTEGER NOT NULL, engine_id INTEGER NOT NULL, state TEXT, active INTEGER,
waiting INTEGER, total_requests INTEGER, mem_used INTEGER, mem_ceiling INTEGER, pressure TEXT)` with
index on `(engine_id, ts)`; `alert_events(id INTEGER PRIMARY KEY AUTOINCREMENT, key TEXT NOT NULL,
subject TEXT NOT NULL, severity TEXT NOT NULL, peak TEXT NOT NULL, text TEXT NOT NULL,
started_at INTEGER NOT NULL, cleared_at INTEGER, ended TEXT NOT NULL DEFAULT '')` with indexes on
`started_at` and `cleared_at`.

- [ ] **Step 1: Write the failing tests** in `internal/store/monitor_test.go` (use the package's
  existing temp-database helper):

```go
func TestSaveTickStoresUnknownAsNull(t *testing.T) // HostSample{CPUPct: 12, GPUPct: -1, MemUsed: -1, ...}
// → raw SELECT shows gpu_pct IS NULL and mem_used IS NULL; HostSeries returns GPUPct == -1, MemPct == -1, CPUPct == 12
func TestSaveTickAppliesAlertDiffInOneTransaction(t *testing.T)
// Opened 2 events, then a second SaveTick with Updated{ID, Severity:"critical", Peak:"critical"} and
// Closed{ID, ClearedAt, Ended: EndedCleared}; OpenAlertEvents returns exactly the one left open,
// with Severity "critical"; a SaveTick whose diff closes an unknown ID returns an error and stores no samples
func TestAlertEventsSinceIncludesStartedOrClearedAfterFrom(t *testing.T)
// event A started before From and cleared after → included; B started and cleared before From → not;
// C started after From, open → included; ordered newest StartedAt first; Severity/Subject filters work; Limit honoured
func TestHostSeriesBucketsAverages(t *testing.T) // 4 samples in one 5-minute bucket → one point, mean CPU
func TestEngineSeriesUpShare(t *testing.T)       // 3 running + 1 down in a bucket → UpShare 0.75
func TestSpeedSeriesFromRequestLog(t *testing.T)
// request_logs rows for engine "oMLX": streamed, ttft 200 ms, duration 2200 ms, out 100 tokens → 50 tok/s;
// rows with ttft_ms = 0, out_tokens = 0, or another engine are ignored
func TestCountsSince(t *testing.T)
// tokens = Σ(in+out) since; Requests counts every request_logs row since; Renders counts
// path '/v1/images/generations' with status_code < 400 since; RendersEver true when any image row exists at all
func TestPruneMonitor(t *testing.T) // samples older than 7 days and events cleared over 90 days ago go; open events stay
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/store/ -run 'SaveTick|AlertEvents|Series|CountsSince|PruneMonitor' -count=1`
Expected: FAIL (undefined: `HostSample`, …)

- [ ] **Step 3: Implement the schema and the methods.** All writes in `SaveTick` go through `s.w`
  in one transaction (samples, then Opened, Updated, Closed; an `Updated`/`Closed` that affects 0 rows
  is an error and rolls back). Reads use `s.r`. Bucketing is `GROUP BY ts / bucketSeconds` with
  `AVG` (which skips NULL; an all-NULL bucket reads back as -1). `SpeedSeries` averages
  `out_tokens * 1000.0 / (duration_ms - ttft_ms)` over `streamed = 1 AND ttft_ms > 0 AND
  duration_ms > ttft_ms AND out_tokens > 0`, bucketing `request_logs.ts` (RFC 3339 text) with
  `strftime('%s', ts)`. `PruneMonitor` deletes in batches like `PruneLogs`.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./internal/store/ -count=1`
Expected: PASS (the whole package, so the schema change breaks nothing)

- [ ] **Step 5: Commit**

```bash
git add internal/store/monitor.go internal/store/monitor_test.go internal/store/db.go
git commit -m "feat(store): monitor samples, alert events and their queries"
```

---

### Task 2: Alert rules

**Files:**
- Create: `internal/alert/alert.go`, `internal/alert/alert_test.go`
- Reference: `omlx-manager/alert/alert.go` and `alert_test.go` (port the rules, `Resolve`, `Stall`
  and their table tests; drop budget, notifications and `Tracker`)

**Interfaces:**
- Consumes: `host.Reading` (`internal/host/sysmon.go`)
- Produces (package `alert`):

```go
type Severity int
const (Info Severity = iota; Warning; Critical)
func (s Severity) String() string // "info", "warning", "critical"
func ParseSeverity(s string) Severity

const (
	KeyEngineDown = "engine-down"; KeyEngineStopped = "engine-stopped"; KeyEngineAuth = "engine-auth"
	KeyMemory = "memory"; KeyDisk = "disk"; KeyThermal = "thermal"; KeyPressure = "pressure"
	KeyStall = "stall"; KeySupervisors = "supervisors"; KeyForeignPort = "foreign-port"
	KeyQuota = "quota"; KeyGap = "gap"
)
const SubjectHost, SubjectGateway = "host", "gateway42"
func EngineSubject(id int) string   // "engine:3"
func ClientSubject(name string) string // "client:alice"

type Thresholds struct {
	MemWarnPct           float64 `json:"mem_warn_pct"`
	MemCritPct           float64 `json:"mem_crit_pct"`
	DiskWarnPct          float64 `json:"disk_warn_pct"`
	DownAfter            int     `json:"down_after_polls"`
	StallAfter           int     `json:"stall_after_polls"`
	EngineCritAfterHours float64 `json:"engine_crit_after_hours"`
	QuotaWarnPct         float64 `json:"quota_warn_pct"`
}
func Defaults() Thresholds // {90, 95, 95, 2, 3, 0, 90}
func (t Thresholds) Resolve() Thresholds

type Supervisor struct{ Conflict bool; Port int; PortOwner string; PortPID int } // PortOwner "" = no foreign process
type Engine struct {
	Subject, Name        string
	IsOMLX               bool
	State                string    // "running", "down", "auth"; "" = unknown this tick
	Fails                int       // consecutive "down" reads
	DownSince, StoppedAt time.Time // StoppedAt non-zero = stopped from the page
	Pressure             string
	Waiting, WaitStreak  int
	Supervisor           *Supervisor // nil = nothing to report
	SupervisorProbed     bool        // false = not probed this tick: its families are unknown.
	                                 // The monitor sets it true (Supervisor nil) for engines not on this Mac.
}
type Quota struct{ Client string; Limit, Used int }
type Input struct {
	Now        time.Time
	Host       *host.Reading // nil = no reading this tick
	Engines    []Engine
	Quotas     []Quota
	QuotasRead bool
}
type Alert struct{ Key, Subject string; Severity Severity; Text string }
type Family struct{ Key, Subject string } // Subject "*" = every subject
type Result struct{ Alerts []Alert; Unknown []Family }
func (r Result) IsUnknown(key, subject string) bool
func Evaluate(in Input, t Thresholds) Result

type Stall struct{ /* port */ }
func (s *Stall) Observe(total int64, waiting int) int
```

Rules and exact copy (in this order):

| Key | Fires | Severity | Text |
|---|---|---|---|
| `engine-stopped` | `StoppedAt` set and `State != "running"` | Warning | `"%s is stopped (by the admin, %s)"`, name, `StoppedAt.Local().Format("15:04")` |
| `engine-down` | not stopped, `State == "down"`, `Fails >= DownAfter` | Critical if `IsOMLX`, or if `EngineCritAfterHours > 0` and `Now − DownSince ≥` that; else Warning | `"%s is not answering"` |
| `engine-auth` | `State == "auth"` | Warning | `"%s rejects its API key"` |
| `pressure` | `Pressure` soft/warning, hard/critical | Warning / Critical | `"%s: model memory pressure is %s"` |
| `stall` | `WaitStreak >= StallAfter` | Warning | `"%s: %d request(s) queued and none completing"` |
| `supervisors` | `Supervisor.Conflict` | Warning | `"%s is run by two services (Homebrew and the launchd agent); they fight over the port"` |
| `foreign-port` | `Supervisor.PortOwner != ""` | Warning | `"Port %d is held by %s (pid %d), which no service started"` |
| `memory` | host mem % ≥ warn / ≥ crit | Warning / Critical | `"System memory %.0f%% used"` |
| `disk` | disk % ≥ warn | Warning | `"Disk %.0f%% full"` |
| `thermal` | `Thermal == "warning"` | Critical | `"macOS reports thermal throttling"` |
| `quota` | used ≥ `QuotaWarnPct` % and < 100 % / ≥ 100 % | Warning | `"%s has used %.0f%% of its daily token quota"` / `"%s has used its daily token quota and is refused until 00:00 UTC"` |

Unknown families (returned in `Result.Unknown`, so the monitor keeps their open events as they are):
`State == ""` → the five engine keys for that subject; `!SupervisorProbed` → `supervisors` and
`foreign-port` for that subject; `Host == nil` → `memory`, `disk`, `thermal` for `host`; a host field
< 0 (or `Thermal == ""`) → its own key; `!QuotasRead` → `quota` for `"*"`.

- [ ] **Step 1: Write the failing tests** — port `TestEvaluateRules`, `TestResolveRepairsNonsense`,
  `TestStall`, `TestStallFirstPollIsABaselineEvenAtZeroTotal` as table tests over the new types, and add:

```go
func TestOMLXDownIsCriticalOtherEnginesWarn(t *testing.T)
// oMLX Fails 2 → Critical; openai_compat Fails 2 → Warning; Fails 1 → no alert
func TestEngineTurnsCriticalAfterHours(t *testing.T)
// EngineCritAfterHours 2, DownSince Now−3h → Critical; Now−1h → Warning; hours 0 → Warning forever
func TestStoppedByAdminIsAWarningNotAnOutage(t *testing.T)
// StoppedAt set, State "down", Fails 9 → exactly one alert, Key engine-stopped, Warning, text contains "(by the admin, "
func TestUnknownHostLeavesHostFamiliesUnknown(t *testing.T)
// Host nil → no host alerts and IsUnknown("memory","host") true; Host{MemUsed:-1, DiskUsed:50,DiskTotal:100,...}
// → IsUnknown("memory","host") true, IsUnknown("disk","host") false
func TestUnknownEngineStateLeavesEngineFamiliesUnknown(t *testing.T)
func TestSupervisorFamiliesUnknownWhenNotProbed(t *testing.T)
func TestQuotaAlerts(t *testing.T)
// 90/100 → warning "…used 90% of its daily token quota"; 100/100 → "…is refused until 00:00 UTC";
// Limit 0 → nothing; QuotasRead false → IsUnknown("quota","client:x") true
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/alert/ -count=1`
Expected: FAIL (package does not exist yet)

- [ ] **Step 3: Implement `internal/alert/alert.go`** to the table above. Keep omlx-manager's
  `Resolve` repair rule (critical below warning lowers the default warning, or raises critical to a
  user-set warning) and add `QuotaWarnPct` (default 90, clamped to 1–100).

- [ ] **Step 4: Run the tests, then the mutation check**

Run: `go test ./internal/alert/ -count=1` → PASS.
Then delete the `StoppedAt` branch temporarily, run again → `TestStoppedByAdminIsAWarningNotAnOutage`
must FAIL; restore it. Do the same with the `Host == nil` unknown family →
`TestUnknownHostLeavesHostFamiliesUnknown` must FAIL; restore.

- [ ] **Step 5: Commit**

```bash
git add internal/alert/
git commit -m "feat(alert): the box's alert rules, ported from omlx-manager"
```

---

### Task 3: The monitor

**Files:**
- Create: `internal/monitor/monitor.go`, `internal/monitor/diff.go`, `internal/monitor/monitor_test.go`,
  `internal/monitor/diff_test.go`

**Interfaces:**
- Consumes: Task 1 types and methods, Task 2 `alert.*`, `engine.Config`, `host.Reading`,
  `host.Service`, `store.QuotaUsage`.
- Produces (package `monitor`):

```go
type EngineReading struct {
	State               string // "running", "down", "auth"; "" = could not tell
	Active, Waiting     int    // negative = unknown
	TotalRequests       int64
	MemUsed, MemCeiling int64
	Pressure            string
	Models              int // loaded models; negative = unknown
}
type Sources struct {
	Engines         func() []engine.Config
	ReadEngine      func(ctx context.Context, c engine.Config) EngineReading
	ReadHost        func(ctx context.Context) host.Reading
	ProbeSupervisor func(ctx context.Context, c engine.Config) *host.Service // nil = not managed on this Mac
	Quotas          func() ([]store.QuotaUsage, error)
}
type Store interface {
	SaveTick(h *store.HostSample, es []store.EngineSample, d store.AlertDiff) error
	LastSampleAt() (time.Time, bool, error)
	OpenAlertEvents() ([]store.AlertEvent, error)
	Setting(key string) (string, bool, error)
	SetSetting(key, value string) error
	PruneMonitor(now time.Time, sampleDays, eventDays int) (int64, error)
}
// Sink is where alert changes go once saved: the seam for a later email or webhook sender.
// None is configured in phase 1; the page reads the store and Latest() instead.
type Sink interface{ AlertsChanged(d store.AlertDiff) }
type Options struct {
	Sources    Sources
	Store      Store
	Interval   time.Duration // < 5 s is raised to 5 s
	SampleDays int
	Now        func() time.Time // nil = time.Now
	Sinks      []Sink
}
const (EventDays = 90; slowEvery = 4; ThresholdsKey = "alert_thresholds"; adminStopsKey = "monitor_admin_stops")
const KeyStorage = "storage" // in-memory only: the monitor could not save (see SaveTick errors)

type EngineStatus struct {
	Config               engine.Config
	Reading              EngineReading
	DownSince, StoppedAt time.Time
	Supervisor           *host.Service // last probe; nil when never probed or not on this Mac
}
type Snapshot struct {
	At      time.Time // zero = no tick yet
	Host    host.Reading
	HasHost bool
	Engines []EngineStatus // in Sources.Engines() order
	Open    []store.AlertEvent
}

func New(o Options) *Monitor
func (m *Monitor) Run(ctx context.Context) // Tick now, then every Interval; PruneMonitor hourly; returns when ctx is done
func (m *Monitor) Tick(ctx context.Context)
func (m *Monitor) Latest() Snapshot
func (m *Monitor) RecordAdminStop(engineID int)
func (m *Monitor) ClearAdminStop(engineID int)
func LoadThresholds(st Store) alert.Thresholds // setting ThresholdsKey (JSON) over Defaults, Resolved
func SaveThresholds(st Store, t alert.Thresholds) error

// diff.go
func diffAlerts(open []store.AlertEvent, res alert.Result, engineIDs map[int]bool, now time.Time) store.AlertDiff
```

One `Tick`: read the thresholds and admin stops (settings); read the host and every engine in
parallel under one deadline of `Interval − 1 s`; on every `slowEvery`-th tick (and the first)
probe supervisors of engines where `ProbeSupervisor` is non-nil and read quotas; update per-engine
`Fails`/`DownSince` (reset on running or auth, untouched on unknown) and `alert.Stall`; build
`alert.Input`; `Evaluate`; `diffAlerts`; then gap handling (below); one `SaveTick`; then each `Sink.AlertsChanged` (only
when the diff is not empty and the save worked); then publish the new `Snapshot` under a mutex.
A `SaveTick` error is logged, the in-memory snapshot is still published, and its `Open` list gains
an unsaved event `{Key: KeyStorage, Subject: gateway42, Severity: critical, Text: "gateway42 cannot
save its readings: <error>"}` until a save works again; the diff that failed is recomputed on the
next tick from the open events still in the store. A `Tick` that finds the previous one still
running returns at once.

`diffAlerts`: an alert with no open event → `Opened` (Peak = Severity, StartedAt = now); an open event
whose severity or text changed → `Updated` (Peak = the higher); an open event with no alert →
kept if `res.IsUnknown`, closed `EndedEngineRemoved` if its subject is `engine:N` and N is not in
`engineIDs`, else closed `EndedCleared` at `now`.

Gaps: the last tick time is `LastSampleAt()` on the first tick and the previous tick after that. If
`now − last > 3 × Interval`: every open event is closed at `last` with `EndedGatewayStopped`, and an
`Info` event `{Key: gap, Subject: gateway42}` is opened already closed (StartedAt = last, ClearedAt =
now, Ended = cleared) with text `"gateway42 was not running"` on the first tick, or `"Checks paused
(the Mac was asleep or gateway42 was busy)"` later. Rules then run as usual and reopen what is still wrong.

Admin stops: a JSON map `engineID → RFC 3339` in setting `adminStopsKey`; `RecordAdminStop` and
`ClearAdminStop` write it and log with `slog`; a stopped engine whose reading is `"running"` again
clears its own entry.

- [ ] **Step 1: Write the failing tests** with fake sources and an in-memory fake `Store` (in
  `monitor_test.go`) and an injected clock:

```go
func TestDiffOpensUpdatesAndClears(t *testing.T)      // diff_test.go, table-driven over the cases above
func TestDiffKeepsUnknownFamiliesOpen(t *testing.T)    // open memory event + Result{Unknown: memory/host} → no Closed
func TestTickStoresSamplesAndOpensAlert(t *testing.T)
// oMLX reading "down" twice → second Tick opens engine-down Critical; one SaveTick per Tick; Latest().At == clock
func TestTickClearsWhenEngineAnswersAgain(t *testing.T)
func TestTickAfterSleepRecordsGapAndClosesOpenAlerts(t *testing.T)
// open engine-down at t0; next Tick at t0+10min (Interval 15s) → that event Closed with EndedGatewayStopped at t0,
// a gap event Opened with StartedAt t0, ClearedAt t0+10min; then engine-down opens again as a new event
func TestFirstTickAfterRestartUsesLastSampleAt(t *testing.T) // store's LastSampleAt 1h ago → gap text "gateway42 was not running"
func TestRemovedEngineClosesItsAlerts(t *testing.T)
// open engine-down for engine:7; Sources.Engines() no longer lists 7 → Closed EndedEngineRemoved; nothing new for 7
func TestSlowReadsEveryFourthTick(t *testing.T) // ProbeSupervisor and Quotas called on ticks 1 and 5 only
func TestAdminStopSurvivesRestartAndClearsOnRunning(t *testing.T)
// RecordAdminStop(1); new Monitor on the same fake store; reading "down" → engine-stopped Warning;
// reading "running" → setting no longer lists 1
func TestThresholdsComeFromSettings(t *testing.T) // stored {"mem_warn_pct":50} → a 60% host opens memory Warning
func TestOverlappingTickReturnsAtOnce(t *testing.T)
func TestSaveFailureShowsAsAlert(t *testing.T)
// fake store SaveTick returns an error → Latest().Open has KeyStorage critical; next Tick saves fine → gone,
// and the engine-down that opened during the failure is in the store
func TestSinksGetSavedDiffsOnly(t *testing.T) // a recording Sink sees one call per non-empty saved diff, none on failure
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/monitor/ -count=1`
Expected: FAIL (package does not exist yet)

- [ ] **Step 3: Implement `diff.go`, then `monitor.go`** to the interfaces and rules above.

- [ ] **Step 4: Run the tests with the race detector**

Run: `go test -race ./internal/monitor/ -count=1`
Expected: PASS

- [ ] **Step 5: Commit**

```bash
git add internal/monitor/
git commit -m "feat(monitor): background readings, alert events and gaps"
```

---

### Task 4: Wire the monitor into gateway42

**Files:**
- Create: `internal/monitor/sources.go`, `internal/monitor/sources_test.go`
- Modify: `internal/omlx/snapshot.go` (`Overview.TotalRequests`), `internal/config/config.go`,
  `main.go` (after `engines.Reload`, before `web.New`; stop before `st.Close`),
  `internal/web/server.go` (`Options`, `Server`, `New`), `internal/web/engines_service.go`
  (`handleServiceAction`), `internal/web/engines_service_test.go`

**Interfaces:**
- Consumes: Task 3 `Sources`, `New`, `Run`, `RecordAdminStop`, `ClearAdminStop`.
- Produces:

```go
// internal/monitor/sources.go
func NewSources(reg *engine.Registry, cache *omlx.Cache, runner host.Runner, st *store.Store) Sources
// internal/omlx/snapshot.go
type Overview struct { /* … */ TotalRequests int64 `json:"total_requests"` } // from /api/status total_requests; 0 when unread
// internal/config/config.go
MonitorIntervalSec   int // GW42_MONITOR_INTERVAL, default 15, minimum 5
MonitorRetentionDays int // GW42_MONITOR_RETENTION_DAYS, default 7
// internal/web/server.go
type Options struct { /* … */ OMLX *omlx.Cache; Monitor *monitor.Monitor } // OMLX nil → New makes its own 2 s cache
// Server gains: monitor *monitor.Monitor (nil-safe everywhere: tests run without one)
```

`NewSources`: `ReadEngine` takes `reg.Adapter(c.ID).(*engine.OpenAICompatAdapter)` (nil → `State ""`),
calls `reg.Probe(c.ID, a)` so routing and the sidebar get fresh data, then `cache.Get(ctx, c.ID,
c.Name, a)`, mapping `omlx.StateRunning/StateDown/StateAuth` to `"running"/"down"/"auth"`; when the
overview is `Stale` or not running, every number is -1. `ReadHost` is `host.Sample(ctx, runner,
home)` with `home` from `os.UserHomeDir()`. `ProbeSupervisor` returns `&svc` from `host.Probe(ctx,
runner, port)` only for `engine.TypeOMLX` engines with `host.IsLocalURL(c.BaseURL)`, else nil.
`Quotas` is `st.AllUsers()` then `st.DailyQuotas(users)`.

`main.go`: `cache := omlx.NewCache(2 * time.Second)`; `mon := monitor.New(monitor.Options{Sources:
monitor.NewSources(engines, cache, host.Exec, st), Store: st, Interval: time.Duration(cfg.MonitorIntervalSec)
* time.Second, SampleDays: cfg.MonitorRetentionDays})`; pass `OMLX: cache, Monitor: mon` to `web.New`;
`monCtx, monCancel := context.WithCancel(context.Background())`; `go mon.Run(monCtx)`; on shutdown
`monCancel()` right after `srv.Shutdown` and before the writers are drained.

`handleServiceAction`: after a successful `stop`, `ws.monitor.RecordAdminStop(id)`; after a
successful `start` or `restart`, `ws.monitor.ClearAdminStop(id)` (both skipped when `ws.monitor == nil`).

- [ ] **Step 1: Write the failing tests**

```go
// internal/monitor/sources_test.go
func TestReadEngineMapsOverviewStates(t *testing.T)   // fake oMLX over httptest: running → numbers; 401 → "auth"; closed → "down", numbers -1
func TestProbeSupervisorOnlyForLocalOMLX(t *testing.T) // remote oMLX → nil; local openai_compat → nil (fake host.Runner)
// internal/web/engines_service_test.go
func TestServiceStopRecordsAdminStop(t *testing.T)
// existing fake-runner stop path, with a real monitor over the test store: after the stop, the store's
// "monitor_admin_stops" setting lists the engine; after a start, it no longer does
// internal/config/config_test.go (new test beside TestDefaultPort)
func TestMonitorSettings(t *testing.T) // GW42_MONITOR_INTERVAL=2 → 5; unset → 15; GW42_MONITOR_RETENTION_DAYS unset → 7
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/monitor/ ./internal/web/ ./internal/config/ -run 'ReadEngine|ProbeSupervisor|AdminStop|Monitor' -count=1`
Expected: FAIL

- [ ] **Step 3: Implement** the interfaces above.

- [ ] **Step 4: Run the full suite and a smoke start**

Run: `go vet ./... && go test ./... -count=1` → PASS.
Then `GW42_MONITOR_INTERVAL=5 ./devserver.sh` for 20 s, and check that
`sqlite3 <its db> 'select count(*) from host_samples'` is at least 3. Stop it.

- [ ] **Step 5: Commit**

```bash
git add internal/monitor/sources*.go internal/omlx/snapshot.go internal/config/ main.go internal/web/server.go internal/web/engines_service*.go
git commit -m "feat(monitor): start it with gateway42 and record stops made from the page"
```

---

### Task 5: The daily check (data)

**Files:**
- Create: `internal/web/dailycheck.go`, `internal/web/dailycheck_test.go`
- Move: `compactCount` and `groupThousands` from `internal/web/dashboard_summary.go` into `dailycheck.go`
  (with their tests), ahead of Task 6 removing that file

**Interfaces:**
- Consumes: `monitor.Snapshot`, `store.AlertEvent`, `store.DayCounts`.
- Produces:

```go
type Figure struct{ Label, Value, Note string; Level string } // Level "", "warn", "crit"
type Action struct{ Label, Href string; StartEngineID int }     // StartEngineID > 0 → a Start button
type AttentionItem struct{ Severity, Text, Evidence string; Action Action }
type TimelineItem struct{ When, Text, Severity string }
type SinceVisit struct{ Label string; Items []TimelineItem; More int }
type EngineCard struct{ ID int; Name, State, StateText, Detail, Href string }
type DailyCheck struct {
	Ready             bool // false before the monitor's first tick
	Headline, Lede    string
	Figures           []Figure
	Attention         []AttentionItem
	Since             SinceVisit
	Engines           []EngineCard
}
type dailyInput struct {
	Snap       monitor.Snapshot
	Events     []store.AlertEvent // from AlertEvents{From: From, To: Now}
	From       time.Time          // the previous visit, or Now−24h on the first
	FirstVisit bool
	Counts     store.DayCounts
	CountsOK   bool
	Now        time.Time
	Loc        *time.Location
}
func buildDailyCheck(in dailyInput) DailyCheck
const lastVisitKey = "dashboard_last_visit"
```

Copy and rules:
- `Headline`: `"Everything is running."` with no open warning or critical event; else the worst open
  event's text plus `" since 15:04"` (its start, local; `"since Mon 15:04"` when not today), ending in a full stop.
- `Lede`: `"%d model(s) loaded, using %s of oMLX's %s."` summed over running oMLX engines (GiB, one
  decimal); `"No oMLX engine is answering."` when none is running; omitted when there is no oMLX engine.
- `Figures`: `Mac memory` (Value `"%s of %s GiB"`, Level from the memory thresholds), `Tokens
  today` (Value `compactCount(tokens)`, Note `"since 00:00"`), and `Renders today` when
  `Counts.RendersEver`, else `Requests today` (both Note `"since 00:00"`). A figure that could not be
  read has Value `"—"` and Note `"not available"`.
- `Attention`: open events with severity ≥ warning, critical first, then newest. Actions:
  `engine-down` on a local oMLX engine whose `Supervisor != nil && Supervisor.Active() != nil` →
  Start (`StartEngineID`); other
  `engine-down`/`engine-auth` → `"Check its connection"` → `/admin/engines/config?engine=N#set-connection`;
  `pressure`/`stall` → `"Open the engine"` → `/admin/engines?engine=N`; `supervisors`/`foreign-port` →
  `"Open Host & logs"` → `/admin/engines/service?engine=N`; `memory`/`disk`/`thermal` → `"Open System"`
  → `/admin/system`; `quota` → `"Open Clients"` → `/admin/clients`; `engine-stopped` → Start.
- `Since`: Label `"Since your last visit (%s)"` with the previous visit as `"Mon 2 Jan, 15:04"`, or
  `"In the last 24 hours"` on the first visit. Items newest first; `When` is `"15:04"` (today),
  `"Mon 15:04"` (this week) or `"2 Jan 15:04"`, and a closed event shows its span `"02:10–02:14"`.
  Closed events read `"%s (until 02:14)"`. At most 20 items; `More` counts the rest.
- `Engines`: one card per engine in snapshot order. `StateText`: `"Running"`, `"Not answering since
  15:04"`, `"Key rejected"`, `"Stopped by the admin"`, `"Checking…"`; `Detail` for oMLX
  `"%d models · %s GiB"`.

- [ ] **Step 1: Write the failing tests**

```go
func TestDailyCheckEverythingRunning(t *testing.T)        // no open events → "Everything is running."
func TestDailyCheckHeadlineIsWorstOpenAlert(t *testing.T) // warning disk + critical engine-down → engine text "… since 10:02."
func TestDailyCheckStartOnlyForLocalOMLX(t *testing.T)    // local oMLX down with Supervisor → StartEngineID; remote → connection link
func TestDailyCheckFirstVisitShowsLast24Hours(t *testing.T) // FirstVisit → Label "In the last 24 hours"
func TestDailyCheckTimelineSpansAndCollapse(t *testing.T) // closed 02:10→02:14 → When "02:10–02:14"; 25 events → 20 items, More 5
func TestDailyCheckNotReadyBeforeFirstTick(t *testing.T)  // Snap.At zero → Ready false
func TestDailyCheckUnknownFiguresSayNotAvailable(t *testing.T) // HasHost false → Mac memory "—", "not available"; CountsOK false → tokens "—"
func TestDailyCheckRendersOnlyWhenEverRendered(t *testing.T)
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/web/ -run DailyCheck -count=1` → FAIL

- [ ] **Step 3: Implement `buildDailyCheck`** (pure: no store, no clock, no I/O).

- [ ] **Step 4: Run them to verify they pass**

Run: `go test ./internal/web/ -run 'DailyCheck|CompactCount|GroupThousands' -count=1` → PASS

- [ ] **Step 5: Commit**

```bash
git add internal/web/dailycheck*.go internal/web/dashboard_summary*.go
git commit -m "feat(web): the daily check's headline, attention list and timeline"
```

---

### Task 6: The dashboard page

**Files:**
- Modify: `internal/web/handlers.go` (`handleAdminPanel`), `internal/web/pages.go` (`DashboardData`,
  `BaseData`, `newBaseData`), `internal/web/server.go` (routes), `templates/dashboard.html`,
  `templates/base.html` (alert count beside Dashboard), `static/gateway42.css`
- Create: `internal/web/dashboard_check_test.go`
- Delete: `internal/web/dashboard_summary.go`, `dashboard_summary_test.go`, `omlx_tile.go`,
  `omlx_tile_test.go`, `dashboard_engines_test.go`; `handleAdminPanelEngines` and its route; the
  `engine-status` card, its polling script and the KPI grid in `dashboard.html`

**Interfaces:**
- Consumes: Task 5 `buildDailyCheck`, `lastVisitKey`; Task 1 `AlertEvents`, `CountsSince`;
  `ws.monitor.Latest()`.
- Produces: `DashboardData.Check DailyCheck` (replaces `Summary`, `OMLXTile`, `EngineStatus`,
  `EngineModels`, `EngineURLs`); `BaseData.OpenAlerts int` and `BaseData.AlertsCritical bool`;
  `GET /admin/panel/live` → the `daily-check` template alone (admin only, 401 otherwise); template
  `{{define "daily-check"}}` wrapping everything in `<section id="daily-check">`.

Handler: read `lastVisitKey` (RFC 3339; missing → first visit), build with `From` = that time (or
now − 24 h), then on a full page load only, `SetSetting(lastVisitKey, now)`. `/admin/panel/live`
builds with the same stored value and never writes it. Counts use `since` = today's local midnight.
With `ws.monitor == nil` the check is `Ready: false`.

Page script (in `dashboard.html`): every 30 s fetch `/admin/panel/live` and swap `#daily-check`'s
outer HTML (401 → `location.href = '/'`); Start buttons (`<button data-start="{{.StartEngineID}}">`) post to
`/admin/engines/{id}/service/start` with header `X-CSRF-Token` from `<meta name="csrf-token">`,
disable themselves while waiting, show the JSON `message` beside the button, then refresh the section.
Start never asks first.

Before the first tick the section reads `"Reading the box…"`.

- [ ] **Step 1: Write the failing tests** (`dashboard_check_test.go`, through the router with
  `serveEngines`-style helpers and a real monitor over the test store, ticked once with fake sources)

```go
func TestDashboardShowsDailyCheck(t *testing.T)      // body has id="daily-check", the headline, "Since your last visit" or "In the last 24 hours"
func TestDashboardMovesLastVisitOnlyOnFullLoad(t *testing.T) // GET /admin/panel sets dashboard_last_visit; GET /admin/panel/live leaves it
func TestDashboardLiveRequiresAdmin(t *testing.T)    // anonymous GET /admin/panel/live → 401
func TestDashboardStartButtonForLocalOMLXDown(t *testing.T) // data-start="1" present; X-CSRF-Token used in the script
func TestDashboardReadingTheBoxBeforeFirstTick(t *testing.T)
func TestNavShowsOpenAlertCount(t *testing.T)        // two open events → nav badge "2" on every admin page; none → no badge
func TestOldDashboardPartsAreGone(t *testing.T)      // no "kpi-grid", no id="engine-status"; GET /admin/panel/engines → 404/405
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/web/ -run 'Dashboard|NavShowsOpenAlert|OldDashboard' -count=1` → FAIL

- [ ] **Step 3: Implement** the handler, routes, template and CSS; delete the files and routes listed
  above. Keep the "Token usage by client" and "Token Quotas" panels as they are, below the section.

- [ ] **Step 4: Run the full web suite and look at it**

Run: `go test ./internal/web/ -count=1` → PASS.
Then render it: run `./devserver.sh`, sign in, and take screenshots at 1440 and 900 px wide of the
dashboard with an engine stopped and running. Check the headline, the Start button's result and the
30 s refresh in the browser's network log.

- [ ] **Step 5: Commit**

```bash
git add -A internal/web templates/dashboard.html templates/base.html static/gateway42.css
git commit -m "feat(web): the dashboard opens with the daily check"
```

---

### Task 7: The System page

**Files:**
- Create: `internal/web/system.go`, `internal/web/svgchart.go`, `templates/system.html`,
  `internal/web/system_test.go`, `internal/web/svgchart_test.go`
- Modify: `internal/web/pages.go` (`pageTemplates` gains `"system"`), `internal/web/server.go`
  (route), `templates/base.html` (nav "System" after "Engines & Models"), `templates/engines.html`
  (Host & logs tab: remove the "This Mac" card and its fetch; add a line "The Mac's readings are on the
  <a href="/admin/system">System page</a>."), `internal/web/engines_service.go` (remove
  `handleServiceHost` and its route), `static/gateway42.css`

**Interfaces:**
- Consumes: `ws.monitor.Latest()`, `monitor.LoadThresholds`, Task 1 `HostSeries`, `EngineSeries`,
  `SpeedSeries`, `AlertEvents`.
- Produces:

```go
// svgchart.go
type ChartPoint struct{ At time.Time; V float64 } // V < 0 = unknown: the line breaks there
type ChartSeries struct{ Name, Class string; Points []ChartPoint }
type ChartOpts struct {
	Title, Unit string
	Max         float64 // 0 = the largest value
	From, To    time.Time
}
func lineChart(opts ChartOpts, series ...ChartSeries) template.HTML // viewBox 0 0 600 160, role="img", aria-label=Title
// system.go
func (ws *Server) handleSystemPage(w http.ResponseWriter, r *http.Request) // GET /admin/system?range=24h|7d&subject=…&severity=…
```

Ranges: `24h` (default) buckets 5 minutes; `7d` buckets 30 minutes; anything else → `24h`.
`severity` must be `""`, `info`, `warning` or `critical`, and `subject` `""`, `host`, `gateway42`,
or `engine:N` for a configured engine; anything else is ignored (treated as `""`).

Page sections, in order: **Now** — Processor, Graphics, Memory (`"%.0f%% · %s of %s GiB"`), Disk, Thermal
state, each `"not available"` when unknown and classed `warn`/`crit` when its alert would fire with
the current thresholds; **History** — the range switch, then charts: CPU %, GPU %, Memory %, Disk %
(Max 100), and per engine "Active requests", "Model memory" (used and ceiling, GiB), "Generation
speed" (tok/s from `SpeedSeries` by engine name); **Alerts** — open events, then the history (90 days,
newest first, limit 200) with the subject and severity filters as a GET form.

- [ ] **Step 1: Write the failing tests**

```go
func TestLineChartBreaksAtUnknown(t *testing.T)   // points 10, -1, 20, 30 → two <path> subpaths ("M" twice), no NaN in output
func TestLineChartEscapesTitle(t *testing.T)      // Title `<x>` → aria-label="&lt;x&gt;"
func TestSystemPageShowsNotAvailable(t *testing.T) // monitor tick with Host{GPUPct: -1} → "Graphics" row "not available"
func TestSystemPageRangeAndFilters(t *testing.T)  // ?range=7d → 7-day charts; ?range=x → 24h; ?severity=bogus → unfiltered
func TestSystemPageNavAndAdminOnly(t *testing.T)  // nav link active on /admin/system; anonymous → redirect to /
func TestHostAndLogsTabPointsToSystem(t *testing.T) // Host & logs tab has no "This Mac" card and links /admin/system
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/web/ -run 'LineChart|SystemPage|HostAndLogs' -count=1` → FAIL

- [ ] **Step 3: Implement** the chart helper, the handler and the template; remove the "This Mac"
  card, `handleServiceHost`, its route and the tests that pinned them.

- [ ] **Step 4: Run the full web suite and look at it**

Run: `go test ./internal/web/ -count=1` → PASS.
Then screenshot `/admin/system` at 1440 and 900 px after the dev server has run for a few minutes,
in the light and dark themes.

- [ ] **Step 5: Commit**

```bash
git add -A internal/web templates static/gateway42.css
git commit -m "feat(web): a System page with the Mac's readings, history and alerts"
```

---

### Task 8: The Alerts card in Settings

**Files:**
- Create: `internal/web/alert_settings.go`, `internal/web/alert_settings_test.go`
- Modify: `internal/web/server.go` (route `POST /admin/alert-settings`), `internal/web/pages.go`
  (`SettingsData.Thresholds alert.Thresholds`), `internal/web/handlers.go`
  (`handleAdminSettingsPage` fills it via `monitor.LoadThresholds(ws.store)`), `templates/settings.html`
  (an "Alerts" card above "Reset System")

**Interfaces:**
- Consumes: Task 2 `alert.Thresholds`; Task 3 `monitor.LoadThresholds`, `monitor.SaveThresholds`.
- Produces: `func (ws *Server) handleAlertSettings(w http.ResponseWriter, r *http.Request)`.

Form fields and their bounds (anything else is refused, nothing saved, flash
`"%s must be %s"`, redirect to `/admin/settings-page#alerts`): `mem_warn_pct` and `mem_crit_pct`
1–100 with critical ≥ warning (`"Memory critical must be at or above memory warning"`),
`disk_warn_pct` 1–100, `down_after_polls` 1–20, `stall_after_polls` 1–20,
`engine_crit_after_hours` 0–168 (0 = never), `quota_warn_pct` 1–100. Each field has a one-line hint
under it ("A down oMLX engine is always critical; this is for the others."). On success: save, flash
`"Alert settings saved"`, `slog.Info("alert settings", …)`; the monitor uses them from its next tick.

- [ ] **Step 1: Write the failing tests**

```go
func TestAlertSettingsCardShowsCurrentValues(t *testing.T) // defaults rendered: value="90", value="95", …
func TestAlertSettingsSaves(t *testing.T)                  // valid POST → setting alert_thresholds JSON has the values; flash success
func TestAlertSettingsRejectsNonsense(t *testing.T)
// table: mem_crit_pct 80 with warn 90; mem_warn_pct "abc"; down_after_polls 0; engine_crit_after_hours 200
// → each: flash names the field, stored setting unchanged
func TestAlertSettingsNeedsCSRF(t *testing.T)              // POST without _csrf through the router → 403
```

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/web/ -run AlertSettings -count=1` → FAIL

- [ ] **Step 3: Implement** the handler and the card.

- [ ] **Step 4: Run them to verify they pass**

Run: `go test ./internal/web/ -count=1` → PASS

- [ ] **Step 5: Commit**

```bash
git add internal/web/alert_settings*.go internal/web/server.go internal/web/pages.go internal/web/handlers.go templates/settings.html
git commit -m "feat(web): alert thresholds on the Settings page"
```

---

### Task 9: Documentation and final check

**Files:**
- Modify: `README.md` (a "Daily check and alerts" section after "Admin Dashboard"; the System page;
  `GW42_MONITOR_INTERVAL` and `GW42_MONITOR_RETENTION_DAYS` in "Configuration"; the source layout
  gains `internal/alert` and `internal/monitor`), `templates/help.html` (a short "Alerts" section:
  what each alert means and what to do), the spec's status line (`Status: phase 1 built`)

- [ ] **Step 1: Write the docs** — every alert in Task 2's table, in plain words, with its default
  and where to change it.

- [ ] **Step 2: Run the whole suite, vet and format**

Run: `gofmt -l . && go vet ./... && go test -race ./... -count=1`
Expected: no files listed by gofmt; vet silent; every package `ok`.

- [ ] **Step 3: Commit**

```bash
git add README.md templates/help.html docs/superpowers/specs/2026-12-17-omlx-manager-into-gateway42-design.md
git commit -m "docs: the daily check, the System page and alert settings"
```
