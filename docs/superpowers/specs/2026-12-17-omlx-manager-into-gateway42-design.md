# omlx-manager into gateway42: one page to run the box

Date: 2026-12-17 · Status: approved; all five phases built (archiving omlx-manager's repository is the user's step)
Builds on `2026-12-03-omlx-control-plane-design.md` (its phases 1–5 shipped: live overview, models,
oMLX usage, server config, host and service) and lifts that design's non-goal "no new alerting".

## Intent

gateway42 becomes the single place to run an AI box: its engines (oMLX first, mfluxible next), their
models, starting and stopping them (also when they are down), detailed token statistics, the Mac's
resource use, alerts and logs. omlx-manager, the terminal app that did much of this, is **retired**:
each of its features either moves into gateway42 or is dropped on purpose (see the parity table).

**Who it is for (user, 2026-12-17):** the customer's own admin, someone in the office, not Org42. They
open it most days to check the box is healthy. gateway42 is only ever reached from inside the
customer's network, by design. So the first screen answers "is everything OK, and if not, what do I
do?" in plain words, and the detail is one click away.

## Goals

- **A daily check.** The dashboard says in one sentence whether everything is running, lists what
  needs attention (worst first, each with what to do), and shows what happened since the admin's last
  visit, including what happened while nobody was looking.
- **Every engine on the box managed from the page**: oMLX (done in part) and mfluxible (new) get
  status, models, service start/stop/restart (including from down), and logs.
- **Alerts that run all the time.** A background monitor in gateway42 reads the engines and the Mac
  every 15 s, keeps a history and records when each alert started and cleared.
- **System resource use with history**: CPU, GPU, memory, disk and thermal state, now and over days.
- **Detailed token statistics** from gateway42's own request log: per client, model and engine, over
  time, with speed and errors.
- **omlx-manager can be archived**: nothing routine needs a terminal.

## Non-goals

- Sending alerts outside the page (email, Teams/Slack/ntfy). The user picked "on the page, with
  history" for now; the design leaves a seam so a sender can be added later without rework.
- Managing engines on other machines. Service control stays for engines on this Mac.
- Chat, chat templates and profiles: Chat42 covers them.
- Pricing, cost and a daily money budget: a box has no per-token cost; token quotas already limit use.
- A Dutch interface. Pages stay in English like the rest of gateway42 (my call; a translation is a
  separate project).
- Admin accounts with roles, or an admin-action audit log.
- Rebuilding the admin as a JavaScript app over a JSON API.

## Anti-goals (a failure even if it technically works)

- **A number nobody reported.** A reading the engine or the Mac did not give shows "not available",
  never a zero or a guess (omlx-manager's rule, kept).
- **An alert that clears because a reading failed.** Unknown never raises or clears an alert.
- **A silent outage.** Something went wrong overnight and the dashboard the next morning does not say so.
- **An action that takes the box away without saying what it costs**: stopping oMLX, deleting a
  model, restoring settings, switching the image model.
- **A switch that leaves the box without images.** Switching mfluxible's model must never start a
  download or point `config.toml` at a model that is not on disk.
- **Monitoring you can feel.** The monitor never sits on the request path, a dead engine never slows
  a page, and the probes put negligible load on the engines.
- **Breaking the box installer.** `ai-in-a-box/scripts/install-gateway42.sh` drives the admin pages by
  script (see Constraints).
- **Engine jargon as the explanation.** "pressure: hard" is evidence; the page also says what it means
  and what to do.

## Constraints

**The box** (checked on 2026-12-17 against `ai-in-a-box` and a running box):

- One Mac. oMLX on `127.0.0.1:8000` with Splash, mfluxible on `127.0.0.1:8420`, gateway42 the only
  way in from the network.
- gateway42 runs as the user LaunchAgent `com.gateway42.service`, in the same `gui/<uid>` domain as
  the engines, so `launchctl` and `brew services` work without root.
- oMLX runs under Homebrew's `sh.brew.omlx`; the installer starts it with `omlx start || brew services
  start omlx`. On a Homebrew install `omlx start` runs `brew services start omlx`, so it is **not a
  third supervisor** (checked in oMLX 0.8.6rc2's source); only the oMLX.app (DMG) build manages its
  own server.
- mfluxible runs under **`nl.org42.mfluxible`** (`~/Library/LaunchAgents/nl.org42.mfluxible.plist`,
  `KeepAlive`, log `~/Library/Logs/mfluxible.log`), not omlx-manager's `com.mfluxible.serve`. Its
  image model is set in `~/.config/mfluxible/config.toml` (`model`, `quantize`, `host`, `port`).
  A first start downloads and quantizes the model: the installer waits up to 30 minutes for `/health`.
- `launchctl bootout` is asynchronous: a bootstrap straight after fails with "Bootstrap failed: 5".
  The installer waits until `launchctl print` no longer finds the service; gateway42 must too.
- gateway42 cannot restart itself from its own page; its `KeepAlive` is the only recovery.

**The installer contract.** `install-gateway42.sh` follows `/admin/engines/manage`, takes the CSRF
token from `/admin/engines/add` and posts `engine_type`, `engine_name`, `base_url`, `api_key` to
`/admin/engine-settings`. It adds oMLX as `omlx` and mfluxible as `openai_compat` with
`http://127.0.0.1:8420/v1`. These addresses and fields keep working.

**Engine APIs.**

- oMLX 0.7.x as documented in omlx-manager's README ("Notes on the oMLX API"); `/health` reports no
  version, the memory ceiling floats and is re-read every time, `stats/clear` clears session counters
  only.
- mfluxible: `GET /health` (status, version, `model_loaded`, `available`, `model{…}`, `vlm{…}`,
  `memory{active,cache,peak}_bytes`, missing numbers as null) and `/v1/models`; images through
  `/v1/images/generations` as `b64_json`. It keeps **no render counter**, but every render passes
  through gateway42 and lands in `request_logs`.

**The codebase.** Server-rendered `html/template` pages parsed per page with `base.html`; assets
embedded and served offline (no CDN); SQLite with one writer and a reader pool (`internal/store`);
host tools only through `host.Runner`, so tests never touch this Mac; session auth and CSRF on every
admin POST; state-changing actions logged with `slog` (Logs → System). Engines are stored as JSON under
the `engines` setting and probed on demand through the registry's cache; there is no background loop
today.

## Approaches

| | Approach | Trade-off | Verdict |
|---|---|---|---|
| A | **A monitor first, then the features in phases.** A background loop reads engines and the Mac, stores history and alert events; pages read from it | Something has to run before most visible change; but it is the only way to show what happened while the page was closed | **Chosen** (user, 2026-12-17) |
| B | Port each omlx-manager screen as a page that reads the engines when opened, as gateway42 does today | Fast visible progress, but nothing watches while the page is closed, so the "since your last visit" timeline the user chose cannot exist | Rejected |
| C | Share omlx-manager's packages as a Go module | Pointless once omlx-manager is retired; the 2026-12-03 design already chose copying | Rejected |
| D | Rebuild the admin as a JavaScript app over a JSON API | Throws away the server-rendered pages just reworked; gains the customer admin nothing | Rejected |

Decided with the user: retire omlx-manager (not keep it as an Org42 tool, not a thin client over a
gateway42 API); alerts on the page with history, built so a sender can be added later; mfluxible's
image model can be switched between models already on the box, not downloaded from the page.

## Phases (each ships on its own)

1. **The daily check**: monitor, alert rules and events, the dashboard, a System page with history.
2. **oMLX gaps**: the cost of a stop, will-it-fit before a load, storage view,
   live activity, "why is it slow?", grouped log problems, error hints, the Splash panel.
3. **mfluxible**: a small engine-kind layer, the mfluxible kind and its recognition, its pages and
   service, renders in the statistics, the installer change.
4. **Statistics and logs**: a Usage page over the request log, and one Logs page for every log.
5. **Retire omlx-manager**: parity check, docs, archive.

The user named the engine order (oMLX first, mfluxible next). Putting the daily check before the oMLX
gaps is my call: daily monitoring is what the admin does, and phases 2–4 add to what it shows.

## Phase 1: the daily check

### The monitor (`internal/monitor`, new)

Started from `main` with the registry, the store, `host.Exec` and a clock; stopped on shutdown.
Every tick (default **15 s**, `GW42_MONITOR_INTERVAL`, minimum 5 s):

1. **The Mac**: one `host.Sample` (CPU, GPU, memory as active + wired + compressed, disk, thermal).
2. **Each engine**, in parallel with a short timeout: its live reading. For oMLX the same snapshot the
   Overview uses (up/state, memory used and ceiling, active, waiting, completed total, tok/s, pressure
   level, loaded models); for others whether `/v1/models` answers. The result also refreshes the
   registry's probe cache, so the sidebar and routing stop probing on their own while the monitor runs.
3. **Supervisors of local engines** every fourth tick (about a minute): `brew services` is slow.
4. **Rules** (below) over the readings, then the alert-event diff, then **one batched write** of
   samples and event changes through the store's writer.

The latest readings are kept in memory for pages (fresh when younger than two ticks): the dashboard,
the sidebar and the System page read them. The engine Overview keeps its own live 5 s fetch (with its
2 s snapshot cache), since it is watched while something is happening. The monitor never blocks a
request and never holds a lock a request needs.

**History** (two typed tables, `host_samples` and `engine_samples`, a row per tick, indexed on time):
kept **7 days** (`GW42_MONITOR_RETENTION_DAYS`), pruned with the existing retention pass. About 6,000
rows a day per subject.

**A gap is a fact.** No samples for more than three ticks means gateway42 was not running; the
timeline shows "gateway42 was not running 02:10–02:14" from the gap, and alerts open before it are
closed at the last sample with that reason, never as if they had cleared on their own.

### Alert rules (`internal/alert`, ported from omlx-manager)

Same rules, order and wording as omlx-manager, with the money budget removed:

| Alert | Fires when | Default |
|---|---|---|
| engine not answering | N failed reads in a row; **critical for oMLX** (the chat engine), warning for mfluxible, critical when it stays down past a set number of hours | 2 reads; hours: off |
| engine rejects its key | the engine answers 401/403 | |
| system memory | percent used | warn 90, critical 95 |
| disk | percent full | warn 95 |
| model memory pressure | oMLX reports soft (warning) or hard (critical) | |
| stalled queue | requests waiting and none completing for N reads | 3 |
| thermal | macOS reports throttling | |
| two supervisors / foreign process on the port | `brew` and an agent both loaded, or a process neither started holds the port | |
| client near its quota (replaces budget) | a client at 90% of its daily token quota (warning); at 100% it is being refused (warning) | |

Every engine is watched, local or not; only engines on this Mac get a Start button. **An engine the
admin stopped from the page** is not an outage: the stop is recorded, and until it is started again the
alert reads "oMLX is stopped (by the admin, 10:00)" as a warning instead of "not answering" as critical.

Thresholds live in settings and are editable on a new Alerts card on the Settings page. An alert keeps
its key, so memory going from warning to critical is one event whose severity rose. A reading that
could not be taken leaves the alert as it was.
A reading that hovers at its limit stays one event (built after the phase 1 review): memory and disk
clear two points below the limit, memory pressure and thermal after four good reads in a row.

### Alert events (new table `alert_events`)

One row per occurrence: key, subject (engine id or "host"), severity, peak severity, text, started,
last seen, cleared, and how it ended (cleared, gateway42 stopped, engine removed). Kept **90 days**.
Delivery goes through a small `Sink` interface; the page is the only sink now, and an email or webhook
sender later is another `Sink`.

### The dashboard

    Everything is running.                              (or: "oMLX is not answering since 10:02.")
    2 models loaded, using 38 of 96 GiB.

    [ Memory 38 / 96 GiB ]  [ Tokens today 1.28M ]  [ Renders today 42 ]

    Needs attention                              Since your last visit (Tue 16 Dec, 17:40)
    ● oMLX is not answering  [Start oMLX]        10:02         oMLX stopped answering
      Last answered 10:01 · see its log          02:10–02:14   gateway42 was not running
    ▲ Disk 96% full  [What uses the disk]        Mon 23:05     memory 91% for 12 min

    Engines   [ oMLX · running · 2 models · 38 GiB ]  [ mfluxible · running · flux2-klein-4b ]

    Token usage by client   (existing panel, with a link to the Usage page in phase 4)
    Token quotas            (existing panel)

- The headline is the worst open alert in plain words, else "Everything is running".
- **Needs attention**: open alerts worst first (and, from phase 2, two of the "why is it slow?" findings), each
  with the evidence and the one action that helps, as a button or a link. Start buttons appear only for
  engines on this Mac.
- **Since your last visit**: alert events that started or ended after the admin's previous dashboard
  view, plus gateway42 gaps. "Last visit" is stored per admin account. More than 20 events collapse to
  a count and a link to the System page's history.
- Start runs without asking; stop and restart always confirm.
- The big numbers and engine cards come from the monitor's latest readings, so the page never waits
  on an engine. Tokens and renders "today" count from local midnight on the box. Renders are counted
  by path (`/v1/images/generations`) in `request_logs`, so they show from phase 1, before mfluxible
  is its own kind.
- The headline, Needs attention and the numbers refresh every 30 s while the page is open; "last
  visit" moves only on a full page load.
- The current KPI tiles, Engine status card and oMLX tile fold into this; the builder keeps what still
  earns its place.
- A small count of open alerts sits beside "Dashboard" in the sidebar, on every page.

### The System page (new, in the sidebar)

- **Now**: processor, graphics, memory and disk as percentages with what they are a percentage of,
  the thermal state; a number turns amber or red when its own alert would fire. Moves the "This Mac"
  card off the oMLX Host & logs tab, since the readings are about the whole box.
- **History**: 24 h and 7 d charts of CPU, GPU, memory, disk, and per engine active requests and
  generation tok/s, from the sample tables. Server-rendered inline SVG; no chart library (assets
  must work offline).
- **Alerts**: the open ones, and the event history (90 days) with filters by subject and severity.

## Phase 2: the oMLX gaps

Built as planned in `../plans/2026-12-17-omlx-gaps-phase2.md`. What oMLX 0.8.6rc2's source showed
changed six points; the text below is as built.

- **Start from nothing: dropped** (user, 2026-12-17). The box installs the Homebrew formula, so Start
  already works, also when oMLX is down or not registered. Writing a LaunchAgent could only happen on
  a Mac without the formula, and would be the one action on these pages that installs software to run
  at every login.
- **Stop says what it costs**: requests in flight, the loaded models that leave memory, how long
  reloading them takes at the server's own seconds-per-GiB, and whether oMLX stays down at the next
  login (`brew services stop` unregisters; `bootout` leaves the plist). Port of `stopBlock`.
- **bootout, then wait** until `launchctl print` no longer finds the service before any bootstrap
  (restart and start-after-stop), for every engine.
- **Will it fit, before a load**: the model's size against the live ceiling and against the soft limit
  below it, from which oMLX already unloads to make room; the load estimate
  (`load_seconds_per_gb_estimate`, which is seconds per GiB of resident size), and when it will not
  fit the models most likely evicted (oldest `last_access` first, pinned skipped, marked as an
  assumption).
- **Storage view** on the Models tab: every model by size with last use, the total on disk, and what
  could be freed (unloaded, not pinned, not a favourite, unused for 30 days). Last use comes from
  oMLX's usage history (`/admin/api/usage`, kept 400 days), not from `last_access`: oMLX keeps that in
  memory and clears it on every unload. gateway42's own request log counts as
  use too. Nothing is suggested without 30 days of history, with a gap of more than a week in it, or
  for a model that serves as the draft of another one (`/admin/api/models` says which).
- **Live activity** on the Overview's loaded-models card: per model prefilling, generating or idle,
  active and waiting, idle time; pressure against the soft and hard limits.
- **Why is it slow?** Port `diagnose` onto the Overview: findings with evidence and a hint, worst
  first; a model slower than usual and a busy CPU beside an idle GPU also show under Needs attention
  (the others already have an alert or need no action). "The session's best" becomes the model's own
  best hour of the day before, from `request_logs`: an average over all models drops whenever someone
  switches to a larger one. Speed counts from the first real output: oMLX opens a stream before it has
  read the prompt.
- **Repeated problems** in the server log: port `logtail.Groups` (messages grouped by shape, most
  frequent first, with hints for the recognised ones) as a toggle on the log view.
- **Error hints**: port the one-line hint matcher (out of memory, context length, model not found,
  key rejected, timeout, unreachable) for engine errors shown in flashes.
- **Splash panel** on the oMLX Overview when oMLX serves a model through it: version, and per model
  the memory and its budget, from `/admin/api/global-settings`. oMLX starts Splash on a random port
  with a key it keeps in memory, so gateway42 cannot ask Splash itself; the draft, the yield and the
  acceptance are reported nowhere it can read. No separate Splash engine.

## Phase 3: mfluxible

Built as planned in `../plans/2026-12-18-mfluxible-phase3.md`. What mfluxible 0.9.3's source showed
(below) changed five points: on disk is mfluxible's own saved folder, a switch renames the model in
the model list, the agent's environment can rule the switch out, the log needs its status checks
left out, and the kind carries no install template. The text below is as built.

- **Engine kinds.** `engine.Kind` (label, tabs, reader, service) replaces the `OMLX` booleans for
  pages, tabs, probes and alerts; `HasTab` reads from it. Kinds: `omlx`, `mfluxible`, `openai_compat`
  (no service). The service is a `host.ServiceSpec`: name, Homebrew formula (oMLX only), launchd
  agents, log path, start wait, and which log lines are status checks. No install template or binary
  paths: they served "start from nothing", which phase 2 dropped. The figures only oMLX has (the
  dashboard lede, model speeds, *Why is it slow?*, oMLX's admin API sections) still test for oMLX.
- **Recognition.** A local `openai_compat` engine whose `/health` has mfluxible's shape (a JSON
  object with a boolean `model_loaded`, a `model` object carrying `quantize` or `supports_guidance`,
  and a `memory` object) is switched to `mfluxible` by the monitor, once per engine: the IDs switched
  are remembered, so an admin who sets the type back is not overruled. It is logged and noted on the
  timeline ("gateway42 recognised mfluxible as the image engine …"). The add form and the Settings
  Type select offer "mfluxible (images)". Routing does not change: every kind is served by the same
  adapter.
- **Installer**: `install-gateway42.sh` reads the add form once and posts `engine_type=mfluxible`
  when it offers that option, else `openai_compat` (recognition then fixes it). In `ai-in-a-box`,
  branch `gateway42-mfluxible-kind`.
- **Overview**: the model it runs (label, quantization, default steps, and what it takes besides a
  prompt, only where `/health` says true) or that it is still loading; the vision worker when vision
  is on; MLX memory active / cache / peak, each "not available" when not reported; renders today
  through gateway42 with failures and the average time per render. The oMLX cards are hidden.
- **Service**: `nl.org42.mfluxible`, and `com.mfluxible.serve` if found (two loaded at once are a
  conflict and both are named), start, stop and restart with the wait-then-confirm contract. Stop
  and Restart say what they take away (the running render, the model's memory) and whether it comes
  back at the next login. After the action's usual minute a start goes on as a background job of up
  to **30 minutes** (a first start downloads and quantizes): the header and the dashboard card read
  *Starting since 10:02*, the alert is *mfluxible is starting* instead of *not answering*, another
  action on that engine is refused until it ends, and it fails only when the process exits (launchd's
  run count or last exit changes) or the 30 minutes pass. oMLX's start stays synchronous. The log
  (`~/Library/Logs/mfluxible.log`) parses uvicorn's lines and leaves out the status checks
  (`GET /health`, `/v1/models`, `/metrics` answered 200 or 404), with a count of what it left out.
- **Image model: switch between models already on the Mac** (user, 2026-12-17). The Models tab lists
  what mfluxible supports (`/health`'s `available`), marks the one it runs, and gives each model
  saved on this Mac its size and *Switch*; the others read *Not on this Mac*. The confirm says images
  are unavailable for a few minutes, that the model's name in the model list changes (an app asking
  for the old one gets "model not found"), and whether it fits: the saved folder's size against the
  monitor's last free memory plus what mfluxible's model holds now. When it may not fit the button
  reads *Switch anyway*. gateway42 writes the backup `config.toml.bak-YYYYMMDD-HHMMSS` first (never
  over an existing file; when it fails, nothing is changed), then rewrites only the top-level `model`
  value, atomically and with the file's mode kept, and restarts the agent. The switch is a
  background job: done when `/health` reports the new model loaded; when a new process reports
  another model, the process exits, or 10 minutes pass, the backup is put back and mfluxible
  restarted again, and the job (chip *Switching*, *Putting … back*, the dashboard's "starting") runs on
  until the old model answers, or says that it did not. While a start or a switch runs, the header's
  chip and the engine lists read *Starting* or *Switching*, not *Not answering*, and the Models tab
  reloads when it ends. No switch is offered when the agent's environment sets `MFLUXIBLE_MODEL`, when no
  file is read (`MFLUXIBLE_CONFIG=none`), when `lora_paths` or `MFLUXIBLE_LORA_PATHS` is set, or when
  the model line cannot be read; the tab says which. Downloading image models stays Org42's job.
- **Renders in the statistics**: from `request_logs` (`/v1/images/generations` to the mfluxible
  engine). The Usage tab shows the last 30 local days: totals, then per day and per client, each with
  failures and average duration.

### What mfluxible's source settles

Read on 2026-12-18 in mfluxible 0.9.3 as the installer puts it in `~/mfluxible-env`, and on this
Mac's own setup (files only; port 8420 was not contacted).

1. **On disk is a saved folder, not the Hugging Face cache.** mfluxible quantizes a model once and
   saves it as `<model_dir>/<key>-q<bits>/`, with `transformer/model.safetensors.index.json` as the
   marker it checks itself (`engine.py`, `_saved_model_dir`). `<model_dir>` is `MFLUXIBLE_MODEL_DIR`
   (`model_dir` in the file), else `$XDG_CACHE_HOME/mfluxible`, else `~/.cache/mfluxible`; `<bits>`
   is `quantize` (default `8`) or `full` (`none`). With that folder present a start loads without
   downloading. A LoRA adds a hash to the folder name (`-lora-<sha>`), which gateway42 does not
   compute: with `lora_paths` set, no switch is offered.
2. **What mfluxible supports** is `/health`'s `available` (every key in its table). The model it runs
   is `model.name`. `/v1/models` lists only that one model.
3. **Switching changes the model's name in the gateway's model list** (`flux2-klein-4b` becomes
   `flux2-klein-9b`). gateway42 has no model aliases. An app that asks for the old name gets "model
   not found" until it uses the new one. The confirmation says so. (Chat42 picks image models from
   that list by name; it does not recognise the `krea-*` keys as image models.)
4. **The real environment beats the file.** A variable in the launchd agent's
   `EnvironmentVariables` wins over `config.toml` (`config.py`). If the agent sets
   `MFLUXIBLE_MODEL`, changing the file does nothing, so no switch is offered. If it sets
   `MFLUXIBLE_CONFIG`, that file is the one read and changed; `none` means no file is used.
   Otherwise the file is `$XDG_CONFIG_HOME/mfluxible/config.toml` (XDG paths count only when
   absolute), else `~/.config/mfluxible/config.toml`.
5. **mfluxible's log has no timestamps.** It is uvicorn's `INFO:     message`, and nine lines in ten
   are status checks (`GET /health`, `/v1/models`, `/metrics` from 127.0.0.1), most of them
   gateway42's own. The reader for this kind asks only `/health`, which cuts its own lines by two
   thirds.
6. **The installer's agent has `RunAtLoad` and `KeepAlive`**: a crash restarts it at once, and after
   `bootout` it comes back at the next login.
7. **The kind carries no install template or binary paths.** The spec listed them; they served
   "start from nothing", which phase 2 dropped.

## Phase 4: statistics and logs

Built as planned in `../plans/2026-12-18-stats-logs-phase4.md`. The text below is as built.

**Usage page** (`/admin/usage`, in the sidebar after Engines), over `request_logs`, labelled
"Traffic through gateway42" so it is not confused with oMLX's own per-model history on the engine's
Usage tab. It reads only the database.

- Periods: today (from local midnight), 24 h, 7 d and 30 d (local calendar days, today included);
  filters: client, model, engine. 30 days is the longest range (`GW42_LOG_RETENTION_DAYS`).
- "Requests" counts model work only: chat completions, messages, completions, responses,
  embeddings, images, audio and moderations. Renders are image generations. "Unreported" is an
  answered request (status below 400) on a path that carries token counts, with none; the
  dashboard's panel uses the same rule.
- Totals (requests, input and output tokens, renders, failed, unreported) with the change against
  the same span one period earlier, shown only when the log reaches back to the start of that span.
- An hour-by-day heatmap on a log scale, of tokens, or of requests when the selection has none;
  leaderboards by client, model and engine (top 20, then Other).
- Speed per model, from completed chat requests: time to first token p50 and p95 (from 20
  requests), output tokens per second p50, duration.
- How requests ended: completed, cut short, failed, refused by the daily quota, rejected, refused by
  the rate limit. One rule, first match wins: failed is `upstream_error <> ''` or status 500 and up;
  quota is a 429; rejected any other 4xx; cut short an `outcome`; the rest completed.
- CSV: one row per local day, client, model and engine (`day, client, model, engine, requests,
  renders, input_tokens, output_tokens, unreported, failed, refused_quota, refused_rate_limit`),
  cells that a spreadsheet would run as formulas defused with a leading `'`.
- Days run from local midnight on the box. The quota stays a UTC day, and the quota panel says what
  local time that day starts.
- Two hourly aggregates on the reader pool per page view (the period and the one before), one speed
  read, and the refusal counts. 30 days over a 300,000-row log takes about 1.6 s on an M4 Max. No
  roll-up was built; a covering index on the aggregate's columns halves the main read and is the
  next step if a busy box needs it.

**Refusals by the rate limit** never reach the request log (the middleware runs before it). They
are counted per client per hour in a new table `rate_limited`, held in memory and written every 5
seconds, pruned with the request log and cleared by Reset System.

**Logs page** (`/admin/logs`): one card, one log at a time. Sources: Requests, Gateway, then each
engine with a Host & logs tab (oMLX's server log, mfluxible's log), in the engine list's order. An
unknown source falls back to Requests with a flash. The source, filter and level stay in the
address.

- Search (`host.Terms`, shared by every log): words ANDed, `-word` excludes, case ignored,
  substrings, every character literal. On the request log a request id (`req_` and 16 hex digits)
  is an exact lookup; other words of three characters or more go to the FTS5 trigram index,
  shorter ones to an escaped `LIKE` over the same five columns.
- Levels as floors with counts. Requests: All; Problems (status 400 and up, an `outcome`, or failed);
  Failed. Gateway and engines: All, Info and up, Warnings and up, Errors.
- 25 rows a page for requests and the gateway log. Follow reloads every 3 s and turns off on a page
  past the first. Tools per source: export and Reset System (requests), export of the filtered view
  and Clear (gateway), Repeated problems and Download (an engine).
- The engine's Host & logs tab keeps the last 20 entries at info and up, Follow and Download, and a
  link to its source on the Logs page.

### What the code settled

Read on 2026-12-18 in gateway42 `main` (4f4d97f).

1. **A request refused by the rate limit never reaches the request log**: the middleware order is
   Auth, RateLimit, CSRF, RequestLog. Quota refusals happen inside the handlers and are logged as 429.
2. **An engine's own failure always sets `upstream_error`**, an engine 429 included, so a logged 429
   with an empty `upstream_error` is a quota refusal.
3. **`ts` is fixed-width RFC 3339 UTC**, so `substr(ts,1,13)` is the UTC hour and text comparison is
   chronological.
4. **The request search** used FTS5 trigram over `path, client_ip, user_name, model_served,
   engine_name` as one phrase. Trigram cannot match fewer than three characters, and `request_id` was
   not searched, so the hint "search the id on the Logs page" found nothing until this phase.
5. **The engine log view was already complete** (levels, filter, Repeated problems, status checks
   left out, keys masked, Follow, Download); the Logs page reuses it.
6. **The dashboard counted a failed request as unreported**; the rule now needs status below 400.

## Phase 5: retire omlx-manager

- Walk the parity table below; every row is moved or dropped, with nothing left "later".
- gateway42: README and Help page cover the new pages and the alert thresholds.
- `ai-in-a-box`: `docs/tech-stack.md` stops recommending omlx-manager and `--watch`; it points to
  the System page and alerts. Check whether any box runs omlx-manager `--watch` under launchd and
  remove it.
- omlx-manager: the README says it is retired and points to gateway42. Archiving the GitHub
  repository is the user's own step.

### What the walk settled (2026-12-18)

- **No `--watch` under launchd on this Mac.** `~/Library/LaunchAgents` holds only
  `com.gateway42.service`, `nl.org42.mfluxible` and `sh.brew.omlx`, and no plist there or in
  `/Library/LaunchAgents` or `/Library/LaunchDaemons` names omlx-manager. The box installer never
  installed it. Other boxes cannot be checked from here; omlx-manager's README says how to find and
  remove a hand-made one.
- **The saved Hugging Face token is dropped.** omlx-manager could send a token with a download for a
  gated model; gateway42 sends none, so oMLX uses the token stored on the box (`HF_TOKEN` or its
  login). MLX models are almost all ungated `mlx-community` copies, and moving it would mean a new
  secret in gateway42's database and a POST start for downloads. Cost: a gated model needs Org42 to
  sign oMLX in to Hugging Face on the box.
- **Sub-keys are shown once.** omlx-manager showed every sub-key's full value at any time; gateway42
  shows a new key once, then only its last characters, so a key cannot leak from the page. A lost key
  is rotated, not copied again.

### Parity table

| omlx-manager | Where it goes | Checked 2026-12-18 |
|---|---|---|
| Home (headline, numbers, loaded models, needs attention) | Dashboard (1) | `/admin/panel` |
| Engines screen: add, remove, switch | Engines page (exists) | `/admin/engines/add`, `/admin/engine-remove`, the engine list |
| Models: load, unload, settings, pin, favourite, hide, fetch, delete | Models tab (exists) | `/admin/engines/{id}/models/action` (pin, favourite, hide and their undo, unload, delete), `models/settings`, `/admin/omlx-search` with the download stream; the saved Hugging Face token dropped (below) |
| Models: will-it-fit preview, storage view | Models tab (2) | load preview; `models/storage` |
| Usage: leaderboard, delta, heatmap | Usage page (4); oMLX's own history stays on the engine Usage tab | `/admin/usage` |
| Usage: pricing, cost, budget, forecast | Dropped | dropped |
| Usage: clear session counters | Maintenance (exists) | `config/clear-stats` |
| Splash screen | Panel on oMLX Overview (2) | Splash card on the oMLX Overview |
| Service: both supervisors, start, stop, restart | Host & logs (exists) | `internal/host/service.go` (`sh.brew.omlx`, `com.omlx.serve`), `service/{verb}` |
| Service: stop cost | Engine header (2) | Stop and Restart confirmations |
| Service: start from nothing | Dropped: the Homebrew service covers the box | dropped |
| Sub-keys: create, rotate, delete, copy | Settings (exists) | `subkeys`, `subkeys/{fp}/rotate\|delete`; a key is shown once (below) |
| Activity | Overview (2) | Overview |
| System: numbers, history, health checks | System page (1); checks on Overview (exist) | `/admin/system`; Overview *Checks* card |
| Alerts, macOS notifications, `--watch` | Monitor, dashboard, System page (1); notifications dropped | `internal/monitor`, `internal/alert`; every omlx-manager rule has one (budget → token quota); notifications dropped |
| Why is it slow? | Overview and Needs attention (2) | Overview (`internal/diagnose`) |
| Config: snapshots, diff, restore, editor | Settings (exists) | `config`, `config/snapshots…` (diff, restore, delete) |
| Logs: level, filter, follow; repeated problems | Logs page (4); grouping (2) | `/admin/logs`; Repeated problems |
| Error hints | Flashes (2) | `internal/web/hints.go` |
| Image engine: health, service, renders, checkpoints | mfluxible (3) | mfluxible kind: Overview, Models switch, Usage renders, Host & logs |
| Gateway screen | Dropped: gateway42 is the page | dropped |
| Chat, history, templates, profiles | Dropped: Chat42 | dropped |
| `--print`, `--load`, `--unload`, `--models-json`, `--usage-csv` | Dropped; usage CSV on the Usage page (4) | dropped; `/admin/usage.csv` |
| Themes, toolbar, number keys, palette, copy-to-clipboard | Dropped: terminal-only | dropped |

## Errors and states

- An engine not answering is a state, not an error page: its cards say "not answering since 10:02"
  and offer Start when it is on this Mac.
- The monitor failing to write (disk full) is itself an alert, and the page shows the in-memory
  readings it still has.
- Before the first tick (a fresh start), pages say "Reading the box…" instead of empty figures.

## Testing

Follow the existing conventions: fake `host.Runner` for every tool, fake engines over `httptest`,
an injected clock for the monitor, temp databases. Port omlx-manager's alert and diagnose tests with
their table cases and keep their mutation checks (remove the safety rule; the test must fail). New
tests: a reading failure leaves an alert unchanged; a sample gap closes events as "gateway42 stopped";
since-last-visit picks the right events; the mfluxible recognition switches only a matching local
engine and leaves routing untouched; bootout-then-wait never bootstraps while `launchctl print` still
finds the service; the installer's three addresses keep answering as before; an image-model switch
backs up `config.toml` first, changes only the `model` line, refuses a model not on disk, and
sends nothing when the backup fails.

## Calls made without asking (check these)

- Pages stay in English.
- The daily check is phase 1, before the oMLX gaps.
- Monitor every 15 s, supervisors every minute; samples kept 7 days, alert events 90 days.
- The money budget is dropped and a "client near its quota" alert takes its place.
- oMLX down is critical at once; mfluxible down is a warning (images are optional on a box) that
  turns critical only past a set number of hours.
- Thresholds are editable on the Settings page.
- Every engine raises alerts, local or not; a stop made from the page shows as "stopped by the
  admin" (warning), not as an outage.
- The dashboard refreshes its live parts every 30 s; Start never asks, stop and restart always do.
- The engine Overview keeps its own 5 s live fetch; the dashboard, sidebar and System page read the
  monitor.
- "Last visit" is per admin account (one account today, so an Org42 visit counts as a visit).
- The box-wide "This Mac" readings move to the new System page.
- One Logs page for all logs; engine pages keep a short tail.
- Statistics days start at local midnight; quotas stay on UTC days.
- The engine-kind layer arrives with mfluxible, not before.
- mfluxible saved as `openai_compat` is recognised and switched automatically.
- Splash is a panel on the oMLX Overview, not an engine of its own.
- Charts are server-rendered SVG; no new front-end libraries.

## Left to the builder

- Sample table columns, indexes, and the exact SQL for the statistics.
- Probe timeouts, and whether the 15 s tick needs jitter.
- The exact dashboard markup within `docs/design/org42-dark.md`, and which existing tiles survive.
- How the monitor's readings replace the registry's on-demand probes without changing routing.
- Wording of each alert and hint (start from omlx-manager's).
