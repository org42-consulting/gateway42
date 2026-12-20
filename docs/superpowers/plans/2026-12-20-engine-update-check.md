# Engine Update Check Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Check daily through Homebrew whether an installed engine has an update, and offer an Update
button in the Settings tab's Maintenance card.

**Architecture:** `internal/host` gains the Homebrew calls behind the existing `Runner`. `internal/web`
keeps one JSON state per engine in the settings table, runs checks (hourly look, 24-hour rule) and
runs an update as a `serviceJob`. The card's update block is its own fragment, so Homebrew never
delays the settings, and polling never touches unsaved edits.

**Tech Stack:** Go, html/template, gorilla/mux, inline JS in `templates/engines.html`.

**Spec:** `docs/superpowers/specs/2026-12-20-engine-update-check-design.md`

## Global Constraints

- Work on branch `feat/engine-update-check`, in a worktree under `.claude/worktrees/`. Bring the spec
  and this plan along; both are uncommitted in the main checkout.
- Daily checks are on by default: no stored value means on.
- An update starts only with a click. No dashboard alert about versions or failed checks.
- Limits: `brew update` 5 minutes, `brew upgrade` 2 hours, other brew calls 60 seconds.
- The formula comes from `engine.KindOf(type).Service.BrewFormula`, never from the request.
- No new dependencies. No browser confirm dialogs: use `data-confirm` arming.
- Tests never run the real brew or launchctl, nor contact ports 4200 or 8000.
- Every task ends green on `gofmt -l .` (prints nothing), `go vet ./...`, `golangci-lint run ./...`
  and `go test -race ./... -count=1`.
- Commit messages end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.

## Review Focus

1. `brew outdated <formula>` may exit 1 *because* there is an update. Valid JSON counts as an answer
   whatever the exit code. Task 1, `TestBrewOutdatedExitOne`.
2. With cleanup off, two versions stay installed. The linked one is the installed version. Task 1,
   `TestBrewInfoTwoVersions`.
3. Someone updates oMLX in Terminal: the card must not keep offering that version. Task 2,
   `TestUpdateCardAfterTerminalUpgrade`.
4. The Mac's clock moves back, leaving the last check in the future: the check is due, not postponed.
   Task 2, `TestCheckDue`.
5. An engine is removed and its id used again: the new one must not inherit the old state. Task 2,
   `TestRemoveEngineForgetsUpdates`.

---

### Task 1: Homebrew calls

**Files:**
- Create: `internal/host/brew.go`
- Test: `internal/host/brew_test.go` (uses `fakeRunner` from `probe_test.go`; extend it so a key in
  both `out` and `fail` returns both, and so `Run` answers from the same maps)

**Interfaces:**
- Consumes: `Runner`, `ServiceSpec`, `findBrew`, `noAnswer`, `brewError`.
- Produces:

```go
var ErrNotBrew = errors.New("not installed with Homebrew")

type BrewPackage struct {
	Installed string // the linked version, else the last one installed
	Available string // "" = up to date; set by CheckBrewUpdate only
	Pinned    bool
	Disabled  bool
}

// BrewInfo reads the local state only. ErrNotBrew: no brew, no formula in
// spec, or not installed. Any other error: Homebrew gave no answer.
func BrewInfo(ctx context.Context, r Runner, spec ServiceSpec) (BrewPackage, error)
// CheckBrewUpdate refreshes the package lists, then reads BrewInfo and the available version.
func CheckBrewUpdate(ctx context.Context, r Runner, spec ServiceSpec) (BrewPackage, error)
// BrewUpgrade builds and installs the new version; the error ends with Homebrew's last output.
func BrewUpgrade(ctx context.Context, r Runner, spec ServiceSpec) error
```

Exact commands, in order (`brew` is `findBrew`'s path):

| Function | Commands |
|----------|----------|
| `BrewInfo` | `brew list --versions omlx`, then `brew info --json=v2 omlx` (`Output`) |
| `CheckBrewUpdate` | `BrewInfo`, `brew update` (`Run`), `BrewInfo`, `brew outdated --json=v2 omlx` (`Output`) |
| `BrewUpgrade` | `/usr/bin/env HOMEBREW_NO_INSTALL_CLEANUP=1 HOMEBREW_NO_AUTO_UPDATE=1 brew upgrade --yes --formula omlx` (`Run`) |

JSON fields: info `formulae[0].{linked_keg, pinned, disabled, installed[].version}`; outdated
`formulae[0].current_version`, with an empty `formulae` meaning up to date.

- [ ] **Step 1: Write the failing tests**
  - `TestBrewInfo`: the JSON for 0.8.7 gives `{Installed: "0.8.7"}`; pinned and disabled are read.
  - `TestBrewInfoTwoVersions`: `omlx 0.8.7 0.8.8`, `linked_keg` `0.8.8` gives `Installed == "0.8.8"`.
  - `TestBrewInfoNotBrew`: no brew; `MfluxibleService`; and `brew list` exiting 1 in silence each
    give `errors.Is(err, ErrNotBrew)`. `brew list` failing with `Error:` on stderr does not.
  - `TestCheckBrewUpdate`: asserts the command order, and `Available == ""` for an empty list.
  - `TestBrewOutdatedExitOne`: JSON with `current_version` `0.8.8` plus exit error 1 gives
    `Available == "0.8.8"` and a nil error. Output that is not JSON gives an error.
  - `TestCheckBrewUpdateOffline`: `brew update` fails: an error, and `brew outdated` was never asked.
  - `TestBrewUpgrade`: the exact command. On failure with 100 output lines, the error holds the last
    20 and not line 1.
- [ ] **Step 2:** Run `go test ./internal/host -run Brew`. Expected: build failure, undefined names.
- [ ] **Step 3: Implement `brew.go`.**
- [ ] **Step 4:** Run `go test -race ./internal/host`. Expected: ok.
- [ ] **Step 5: Commit** `feat(host): ask Homebrew for an engine's version and update`

### Task 2: State, daily check and the card

**Files:**
- Create: `internal/web/engine_updates.go`, `internal/web/engine_updates_test.go`
- Modify: `internal/web/server.go` (field `upd *updateState`, routes), `internal/web/handlers.go`
  (`handleRemoveEngine`), `main.go` (beside the monitor), `templates/engines.html` (Maintenance card,
  new `engine-updates` template, config script), `static/gateway42.css` only if existing classes do
  not fit

**Interfaces:**
- Consumes: Task 1; `ws.serviceTarget`, `ws.engineAdapter`, `ws.runner`, `Store.Setting/SetSetting`,
  `renderFragment`, `actionResult`, `when`.
- Produces:

```go
type engineUpdate struct { // JSON under "engine_update:<id>"
	Off       bool      `json:"off,omitempty"`
	TriedAt   time.Time `json:"tried_at"` // last attempt, good or not
	CheckedAt time.Time `json:"checked_at"` // last good check
	Installed string    `json:"installed,omitempty"`
	Available string    `json:"available,omitempty"`
	Err       string    `json:"err,omitempty"` // why the last attempt failed
}

func checkDue(u engineUpdate, now time.Time) bool
func (ws *Server) loadUpdate(id int) (engineUpdate, error)
func (ws *Server) editUpdate(id int, fn func(*engineUpdate)) error // read, change, write under ws.upd.mu
func (ws *Server) startCheck(id int, spec host.ServiceSpec) bool    // false: a check or update already runs
func (ws *Server) RunUpdateChecks(ctx context.Context)              // first look after 1 minute, then hourly
func (ws *Server) lookForUpdates(ctx context.Context, now time.Time) // one look, engines one after another
```

Routes, beside the other `{id}/…` ones:

| Route | Handler |
|-------|---------|
| `GET /admin/engines/{id}/updates` | `handleUpdates`: the fragment |
| `POST /admin/engines/{id}/updates/check` | `handleUpdateCheck`: 202, or 409 if one runs |
| `POST /admin/engines/{id}/updates/daily` (`on=true\|false`) | `handleUpdateDaily`: 200; turning on also starts a check |

Rules:
- Only local engines whose kind has a `BrewFormula` are looked at. `ErrNotBrew` stores nothing, so
  nothing is shown as failed.
- A failed attempt sets `TriedAt` and `Err`, and keeps `CheckedAt` and `Available`.
- A state that cannot be read counts as unknown: the look skips the engine, since it may be off.
- One check runs at a time on this Mac, because `brew update` is machine-wide.
- The fragment calls `BrewInfo` with a 60-second limit; its `Installed` wins over the stored one. The
  stored `Available` is offered only while it differs from `Installed` and `Installed` still equals
  the stored one.
- For a remote engine the fragment answers 200 with its line instead of `serviceTarget`'s 404.
- `main.go` runs `RunUpdateChecks` under `monCtx` and waits for it, as it does for the monitor, before
  `st.Close()`.

Copy:

| State | Text |
|-------|------|
| Not brew | `oMLX was not installed with Homebrew, so gateway42 cannot check it for updates.` |
| Remote | `This engine is not on this Mac, so gateway42 cannot check it for updates.` |
| No answer | `Couldn't ask Homebrew about oMLX.` |
| Never checked | `oMLX 0.8.7 · not checked yet` |
| Checking | `oMLX 0.8.7 · checking…` |
| Up to date | `oMLX 0.8.7 · up to date · checked 11:22` (time from `when`) |
| Available | `oMLX 0.8.7 → 0.8.8 available · checked 11:22` |
| Pinned | adds `It is pinned in Homebrew, so it stays at this version.` |
| Disabled | adds `Homebrew has disabled this formula, so it cannot be updated.` |
| Failed | `Couldn't check at 11:22: <reason>.` plus `Last good check: <when>.` if there was one |

Script: the card holds `<div id="engine-updates" aria-live="polite">`. `load()` fills it after placing
the cards. The fragment's root carries `data-busy` while a check or update runs; the script then
fetches it again every 3 seconds. The actions `update-check` and `update-daily` refresh only this
block, never the whole tab.

- [ ] **Step 1: Write the failing tests**
  - `TestCheckDue`: zero value true; `Off` false; tried 23h59m ago false; 24h ago true; `TriedAt` one
    hour in the future true.
  - `TestLookForUpdates`: an engine never checked is checked and stored; a second look at the same
    time runs no brew command; an engine turned off runs none; a remote one runs none.
  - `TestFailedCheckKeepsLastGood`: `brew update` fails; `CheckedAt` and `Available` unchanged, `Err`
    set, not due again for 24 hours, and the fragment does not contain "up to date".
  - `TestUpdateCardStates`: one case per row of the copy table, asserting its text.
  - `TestUpdateCardAfterTerminalUpgrade`: stored 0.8.7 → 0.8.8, Homebrew says 0.8.8 is installed: no
    "available" in the fragment.
  - `TestUpdateCardEscapes`: an `Err` of `<b>x</b>` is escaped.
  - `TestUpdateDailySwitch`: checked by default; off is stored and survives a new `Server`; turning it
    on starts a check.
  - `TestUpdateCheckOneAtATime`: the second POST answers 409.
  - `TestUpdateRoutesGuarded`: 401 without an admin session, 403 without the CSRF token.
  - `TestRemoveEngineForgetsUpdates`: after removal, `loadUpdate(id)` is the zero value.
- [ ] **Step 2:** Run `go test ./internal/web -run 'Update|CheckDue'`. Expected: build failure.
- [ ] **Step 3: Implement the state, the look and the check.**
- [ ] **Step 4: Implement the handlers, routes, template, script and `main.go` wiring.**
- [ ] **Step 5:** Run `go test -race ./...`. Expected: ok, with `TestConfigCards` still passing.
- [ ] **Step 6: Commit** `feat(web): check engines for updates daily through Homebrew`

### Task 3: The Update button

**Files:**
- Create: `internal/web/engine_upgrade.go`, `internal/web/engine_upgrade_test.go`
- Modify: `internal/web/jobs.go` (`busy`), `internal/web/server.go` (route),
  `templates/engines.html` (`engine-updates`, the job line in `engine-head`, the script)

**Interfaces:**
- Consumes: Tasks 1 and 2; `serviceJob`, `endJob`, `waitHealth`, `host.Probe`, `host.Commands`,
  `host.RunCommands`.
- Produces: `POST /admin/engines/{id}/updates/install` → `handleUpdateInstall` (202);
  `func (ws *Server) upgradeJob(id int, a *engine.OpenAICompatAdapter, spec host.ServiceSpec, from string, job *serviceJob)`;
  `engineUpdate` gains `Result string` and `ResultOK bool`, the last update's outcome, shown until
  the next good check.

Order in the handler: take the job slot under `ws.svc.mu` (409 if this engine has a running job, if
`svc.busy`, or if a check runs), then `BrewInfo`. Answer 409 with the card's reason if it is pinned or
disabled, or if nothing is available, and free the slot. The job has `Verb: "update"`. Put it in
`ws.svc.jobs` directly, **not** through `addJob`, which would tell the monitor the engine is starting
and hide an outage during the build.

Order in the job: `host.Probe`; `BrewUpgrade`; `BrewInfo`; restart if needed; store; `endJob`. Call
`monitor.RecordStarting` only just before the restart. If `Probe` is `Unread`, end the job before
building: gateway42 could not tell what to restart.

| Outcome | Message |
|---------|---------|
| Running, restarted, answers | `Updated to 0.8.8. oMLX is answering.` |
| Was stopped | `Updated to 0.8.8. oMLX was stopped and stays stopped.` |
| Run by hand (`ForeignPort`) | `Updated to 0.8.8. No service runs oMLX, so restart it yourself to use it.` |
| Build failed | `The update failed; oMLX was not restarted. Homebrew said: <tail>` |
| Version unchanged | `Homebrew finished, but oMLX is still 0.8.7.` (failed, no restart) |
| No answer after the restart | `Updated to 0.8.8, but oMLX did not answer after the restart. Its log says why.` (failed) |

Other copy:
- `busy()`: `oMLX is still updating`
- The header and card while it runs: `Updating to 0.8.8, started 12:10. oMLX keeps running until the restart.`
- Button: `Update`, with `data-confirm="Update and restart?"`
- Beside the button: `The update can take a while. At the end oMLX restarts: running requests are cut off and its models leave memory. Homebrew may also upgrade packages oMLX uses or that depend on it.`

- [ ] **Step 1: Write the failing tests** (a fake runner whose installed version changes when the
  upgrade command runs, and which can block in it)
  - `TestUpgradeRestarts`: the commands are the upgrade, then `brew services restart omlx`, in that
    order; the message is the table's; the stored `Installed` is `0.8.8` and `Available` is empty.
  - `TestUpgradeStoppedStaysStopped`, `TestUpgradeForeignPort`, `TestUpgradeBuildFails`,
    `TestUpgradeVersionUnchanged`: the table's message, and no `services` command.
  - `TestUpgradeNoAnswer`: failed, with its message.
  - `TestUpgradeAgentRestarts`: an engine run by `com.omlx.serve` is restarted with
    `launchctl kickstart -k`, not through brew services.
  - `TestUpgradeRefused`: pinned, disabled, nothing available, and a check running each answer 409
    and run no upgrade.
  - `TestUpgradeBlocksServiceActions`: while the build is blocked, service restart and a second
    install answer 409.
  - `TestOutageDuringBuildStillAlerts`: while the build is blocked, the monitor has no starting
    window for the engine.
  - `TestUpdateButtonOnlyWhenAllowed`: the button is there when available, and absent when pinned,
    disabled, up to date or busy.
  - `TestUpgradeGuarded`: 401 and 403, as in Task 2.
- [ ] **Step 2:** Run `go test ./internal/web -run 'Upgrade|UpdateButton|Outage'`. Expected: FAIL.
- [ ] **Step 3: Implement the job, handler, route, template and the script action `update-install`.**
- [ ] **Step 4:** Run `go test -race ./...`. Expected: ok.
- [ ] **Step 5: Commit** `feat(web): update an engine through Homebrew from the Maintenance card`

### Task 4: Documentation and a look at the real thing

**Files:**
- Modify: `README.md` (the Settings paragraph at "*Reload model list* and *Clear live stats*", and the
  package table), `templates/help.html:145`

- [ ] **Step 1: Document** the daily check (on by default, needs internet, fails quietly offline), the
  switch, Update and what it restarts.
- [ ] **Step 2:** Run the full set of checks from Global Constraints.
- [ ] **Step 3: Run a throwaway instance** with its own database on a port other than 4200, 7000 and
  7100. Turn the daily switch off, press Check now, and confirm in the browser that the card shows
  the installed oMLX version and a fresh check time. This runs a real `brew update`.
  **Do not press Update**: it restarts the live engine and needs the user's go-ahead.
- [ ] **Step 4: Commit** `docs: engine update checks`
