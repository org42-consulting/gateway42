# oMLX Config and Service tabs Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Config tab (oMLX server settings, snapshots, sub-keys, reload, clear stats) and Service tab (supervisor status and start/stop/restart, host readings, server log) on the Engines page.

**Architecture:** Port omlx-manager's `cfgsnap` into `internal/omlx/config.go` plus thin oMLX client calls; port `sysmon`, `logtail` and the supervisor probe into a new `internal/host` package behind a swappable command runner; native tabs in `internal/web` that render a shell and load fragments, POSTs with CSRF, JSON `actionResult` answers.

**Tech Stack:** Go, gorilla/mux, html/template, vanilla JS, SQLite (existing store), Org42 CSS tokens.

**Spec:** `docs/superpowers/specs/2026-12-03-omlx-config-service-design.md`

## Global Constraints

- Leave everything uncommitted (user). BASE for task-done = HEAD 202ee69.
- No inline `style=` in templates (`TestTemplatesHaveNoInlineStyles`); light and dark themes.
- Every state change: `slog.Info("omlx admin action", "engine", id, "action", …, "target", …, "ok", …)`; never log a key.
- A sub-key's full value reaches the browser only in the create/rotate response; the page names sub-keys by fingerprint = first 12 hex of SHA-256(key) and tail = last 4 chars.
- `auth.*`, `system.*`, `external_engines.*` are never shown in the editor or stored in snapshots.
- Service tab and its routes only for an oMLX engine whose base URL host is `localhost`, `127.0.0.1`, `::1` or `*.localhost`; otherwise 404 on its routes and no tab link.
- Tabs never wait on oMLX or on host commands: page = shell, data = fragment routes.
- Live checks never stop/restart the user's oMLX, never create/delete real sub-keys, never save or restore settings, never clear stats.

## Review Focus

1. A restore or save that would touch `server.host`/`server.port` — restore skips them (ported `neverRestore`); save of them is allowed but flagged risky and needs a restart. Test: `TestRestorePlanSkipsBinding`.
2. A sub-key fingerprint that matches no current key (deleted meanwhile, stale page) → 404 "sub-key not found", nothing sent to oMLX. Test: `TestSubKeyDeleteUnknownFingerprint`.
3. Two service actions at once (double click) → second gets 409, one command run. Test: `TestServiceActionOneAtATime`.
4. Log file missing or unreadable → the log section says so; the page still works. Test: `TestServiceLogMissing`.
5. Global-settings answer with a secret-named field outside `auth.*` (e.g. `web_search_brave_api_key`) → shown redacted, not editable unless re-typed, never stored in a snapshot unredacted. Test: `TestNormalizeRedactsSecrets` + `TestSnapshotHasNoSecrets`.

---

### Task 1: Config core in `internal/omlx`

**Files:** Create `internal/omlx/config.go`, `internal/omlx/config_test.go`

**Interfaces — Produces:**
- `type Flat map[string]any`; `const Redacted = "<redacted>"`
- `Normalize(raw map[string]any) Flat`, `Diff(a, b Flat) []Change` (`Change{Path; Old, New any; Kind string}`), `PostField(path string) (string, bool)`, `RestorePlan(snap, live Flat) (body map[string]any, apply []Change, skipped []Skip)` (`Skip{Path, Reason string}`), `Editable(live Flat) []string`, `NeedsRestart(path string) bool`, `Risky(path string) string`, `Enum(path string) []string`, `ParseSetting(path string, current any, input string) (any, error)` — ported verbatim from omlx-manager `cfgsnap` (`Parse` renamed `ParseSetting`).
- `GlobalSettings(ctx, a) (map[string]any, error)`; `UpdateGlobalSettings(ctx, a, fields map[string]any) (string, error)`; `type SubKey{Key, Name, CreatedAt string}`; `SubKeys(ctx, a) ([]SubKey, error)` (from `auth.sub_keys`); `CreateSubKey(ctx, a, key, name string) error`; `DeleteSubKey(ctx, a, key string) error` (DELETE with JSON body `{"key":…}`); `ReloadModels(ctx, a) error`; `ClearStats(ctx, a) error`. All bounded by `bounded(ctx)`.

- [ ] Step 1: port cfgsnap_test.go/edit_test.go cases that cover Normalize, Diff, PostField, RestorePlan, Editable, Parse (adapt package/names), plus `TestRestorePlanSkipsBinding` (snap port 8000, live 8001 → skipped with reason, body empty) and `TestNormalizeRedactsSecrets` (`integrations.web_search_brave_api_key:"abc"` → Redacted; `auth.api_key` dropped). Add client tests against `newFake`: `TestUpdateGlobalSettingsSendsFields` (POST body equals fields; `success:false` → error with message), `TestSubKeysFromGlobalSettings`, `TestDeleteSubKeySendsKey` (DELETE /admin/api/sub-keys body `{"key":"k"}`).
- [ ] Step 2: `go test ./internal/omlx/ -run 'Config|Normalize|Diff|PostField|Restore|Editable|Parse|GlobalSettings|SubKey'` → FAIL (undefined).
- [ ] Step 3: port code; client calls via `engine.OMLXJSON`.
- [ ] Step 4: same command → PASS; leave uncommitted.

### Task 2: Snapshot store

**Files:** Modify `internal/store/db.go` (schema + methods); Test `internal/store/config_snapshots_test.go`

**Interfaces — Produces:** `type ConfigSnapshot{ID int64; EngineName, Label, Kind, Version string; TakenAt time.Time; Settings string /* JSON of omlx.Flat */}`; `(s *Store) SaveConfigSnapshot(cs ConfigSnapshot) (int64, error)` — prunes `kind='auto'` beyond newest 30 for that engine; `ListConfigSnapshots(engineName string) ([]ConfigSnapshot, error)` newest first, Settings left empty; `GetConfigSnapshot(id int64) (ConfigSnapshot, error)` (`sql.ErrNoRows` when absent); `DeleteConfigSnapshot(id int64) error`.

- [ ] Step 1: tests `TestConfigSnapshotRoundTrip`, `TestConfigSnapshotPrunesAuto` (35 auto + 2 manual → 30 auto + 2 manual remain, oldest auto gone), `TestConfigSnapshotPerEngine`.
- [ ] Step 2: run → FAIL. Step 3: table `omlx_config_snapshots` in `createSchema`. Step 4: PASS.

### Task 3: Config tab — settings editor and snapshots

**Files:** Create `internal/web/engines_config.go`, `internal/web/engines_config_test.go`; Modify `templates/engines.html` (Config tab link, `config-tab`, `config-body` blocks, JS), `internal/web/server.go`, `internal/web/engines_page.go` (Tabs), `static/gateway42.css`

**Interfaces — Consumes:** Task 1, Task 2. **Produces:** routes `GET /admin/engines/config` (shell), `GET /admin/engines/{id}/config` (fragment `config-body`), `POST /admin/engines/{id}/config` (form `changes` = JSON `{path: typed string|bool}`), `POST …/config/snapshots` (form `label`), `GET …/config/snapshots/{sid}/diff` (fragment `config-restore`: apply + skipped), `POST …/config/snapshots/{sid}/restore`, `POST …/config/snapshots/{sid}/delete`, `POST …/config/reload`, `POST …/config/clear-stats`.

Save flow: read live → `Normalize` → for each change: path must be in `Editable`, `ParseSetting`, `PostField`; drop unchanged; if none → "Nothing changed"; else save an `auto` snapshot labelled "before save" of the live Flat, then `UpdateGlobalSettings`; message names restart-needed paths. Restore: snapshot Flat vs live → `RestorePlan`; auto-snapshot "before restore" first; empty body → "Already matches".

- [ ] Step 1: tests — `TestConfigTabShell` (page has `aria-current="page">Config`, "Loading settings"), `TestConfigBodyGroupsAndFlags` (sections as headings, `server.port` shows risky hint, needs-restart badge, no `auth.` path, redacted field shows "••••" placeholder), `TestConfigSaveSendsPostFields` (`{"sampling.temperature":"0.7"}` → POST `{"sampling_temperature":0.7}`, one auto snapshot stored), `TestConfigSaveRejects` (unknown path, non-editable, bad number → 400, nothing posted), `TestConfigSaveUnchanged` (→ "Nothing changed", no snapshot), `TestSnapshotHasNoSecrets` (stored JSON lacks the secret value and any `auth.`), `TestConfigRestoreDiffAndApply` (diff fragment lists apply and the skipped port; restore posts only body fields), `TestConfigReloadAndClear` (POST paths hit), `TestConfigNeedsCSRF`.
- [ ] Step 2: FAIL. Step 3: implement. Step 4: `go test ./internal/web/ -run Config` PASS.

### Task 4: Sub-keys

**Files:** Create `internal/web/engines_subkeys.go`, `internal/web/engines_subkeys_test.go`; Modify `templates/engines.html` (sub-keys section inside `config-body`, JS showing the new key once with Copy), `internal/web/server.go`

**Interfaces — Produces:** `subKeyFingerprint(key string) string`; `newSubKey() string` = `"omlx-" + 32 hex` (crypto/rand); routes `POST /admin/engines/{id}/subkeys` (form `name`) → `{ok, message, key}`; `POST …/subkeys/{fp}/rotate` → `{ok, message, key}`; `POST …/subkeys/{fp}/delete`.

- [ ] Step 1: tests — `TestSubKeysListMasked` (fragment shows name, `…` + last 4, fingerprint; full key absent), `TestSubKeyCreate` (oMLX got `{"key":K,"name":"ci"}`, response key == K, K matches `^omlx-[0-9a-f]{32}$`, log output lacks K — capture slog via handler swap), `TestSubKeyRotate` (create new same name then delete old, in that order), `TestSubKeyDeleteUnknownFingerprint` (404, no oMLX write), `TestSubKeyNameRequired` (400).
- [ ] Step 2: FAIL. Step 3: implement. Step 4: PASS.

### Task 5: `internal/host` — sysmon, logtail, supervisor

**Files:** Create `internal/host/sysmon.go`, `logtail.go`, `service.go` and their `_test.go`

**Interfaces — Produces:**
- `type Runner interface{ Output(ctx, name string, args ...string) ([]byte, error); Run(ctx, name string, args ...string) ([]byte, error) }`; `var Exec Runner` (real).
- `type Reading{At time.Time; CPUPct, GPUPct float64; MemUsed, MemTotal, DiskUsed, DiskTotal int64; Thermal string}`; `Sample(ctx, r Runner, diskPath string) Reading` (ported; unknown = -1/"").
- `type LogEntry{Time, Logger, Name, Msg string; Level int; Cont []string}`; `ReadLog(path string, maxBytes int64) ([]LogEntry, error)`, `FilterLog(es []LogEntry, minLevel int, q string) []LogEntry`, `MaskSecrets(s string) string`; levels `LevelDebug..LevelError`.
- `type Supervisor{Kind, Label, PlistFile, Command, LogPath string; Installed, Loaded, Running bool; PID int}`; `type Service{Brew, Agent Supervisor; BrewPath, PortOwner string; PortPID int}`; `Probe(ctx, r Runner, port int) Service`; `(Service) Active() *Supervisor`; `(Service) ForeignPort() bool`; `Commands(sup *Supervisor, verb, brewPath, domain string) [][]string` (ported `serviceCommands`); `RunCommands(ctx, r Runner, cmds [][]string) error` (stderr quoted); `GUIDomain() string`; `IsLocalURL(raw string) bool`.

- [ ] Step 1: port sysmon_test.go, logtail_test.go (parse/filter/mask), supervisor_test.go (Active, Commands) with a fake Runner; add `TestProbeBrew` (fake `brew services info omlx --json` output → Brew Loaded/Running/PID/LogPath) and `TestIsLocalURL`.
- [ ] Step 2: FAIL. Step 3: port. Step 4: `go test ./internal/host/` PASS.

### Task 6: Service tab

**Files:** Create `internal/web/engines_service.go`, `internal/web/engines_service_test.go`; Modify `templates/engines.html`, `internal/web/server.go`, `internal/web/engines_page.go`, `static/gateway42.css`

**Interfaces — Consumes:** Task 5. **Produces:** Server fields `runner host.Runner` (default `host.Exec`), `svcBusy` (per-engine mutex map); routes `GET /admin/engines/service` (shell), `GET /admin/engines/{id}/service` (fragment `service-status`), `GET …/service/host` (fragment `service-host`, cached 2 s), `GET …/service/log?level=&q=` (fragment `service-log`, last 200 entries after filter, masked), `POST …/service/{verb}` verb ∈ start|stop|restart → runs `Commands`, then polls `/health` every 500 ms up to 60 s for up (start/restart) or down (stop), answers `{ok, message}`; 409 while another action runs; 400 unknown verb; 404 for non-local engine. Log path: `~/.omlx/logs/server.log`, else `Active().LogPath`. Disk path: home directory's volume.

- [ ] Step 1: tests — `TestServiceTabOnlyLocal` (local engine: tab link + shell; remote base URL: no link, routes 404), `TestServiceStatusShowsSupervisor` (fake runner brew JSON → "Homebrew service", PID, log path), `TestServiceActionRunsCommand` (restart → fake saw `brew services restart omlx`; fake oMLX health up → "oMLX is answering"), `TestServiceStopWaitsForDown`, `TestServiceActionOneAtATime` (409), `TestServiceUnknownVerb` (400), `TestServiceLogFiltersAndMasks` (temp log with WARNING and a `Bearer abcdef123456` line; level=warning keeps it and masks the token), `TestServiceLogMissing`, `TestServiceNeedsCSRF`.
- [ ] Step 2: FAIL. Step 3: implement. Step 4: `go test ./internal/web/ -run Service` PASS.

### Task 7: Docs, gate, live check

- [ ] README oMLX section: Config and Service tabs (what they do, local-only Service, snapshots kept in gateway42, sub-key shown once).
- [ ] `gofmt -l .` empty, `go vet ./...`, `golangci-lint run ./...` 0 issues, `go test -race ./...` ok.
- [ ] Live on :7199 (light + dark): Config renders, filter works, take a manual snapshot and view its diff (no restore, no save); Service shows brew supervisor, host readings, log tail with level filter. No service actions, no sub-key changes.
- [ ] Leave uncommitted; whole-branch review of the uncommitted diff.
