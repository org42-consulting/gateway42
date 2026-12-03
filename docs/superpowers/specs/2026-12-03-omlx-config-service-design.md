# oMLX control plane, phases 4 and 5: Config and Service tabs

Date: 2026-12-03 · Status: approved ("approved, go ahead. Start building")
Parent: `2026-12-03-omlx-control-plane-design.md` (phases 4 and 5)

## Intent

Finish replacing omlx-manager and oMLX's own `/admin` page: an admin changes oMLX's server
settings, keeps and restores snapshots of them, manages sub-keys, and runs the oMLX service on
this Mac (status, start/stop/restart, host readings, the server log) from gateway42.

## Goals

- **Config tab** (`/admin/engines/config`), one per oMLX engine:
  - settings editor over `GET/POST /admin/api/global-settings`, grouped by section, with a
    filter; flags settings that need a restart and risky ones (host, port, model dirs, cache
    dir); sends only changed values
  - snapshots in gateway42's DB: one taken automatically before every save, and named ones by
    hand; secrets are stripped before storing; restore shows the diff first and sends only what
    differs
  - sub-keys: list, create (key shown once, never stored or logged), rotate, delete
  - *Reload model list* (`POST /admin/api/reload`), *Clear live stats*
    (`POST /admin/api/stats/clear`, confirmed)
- **Service tab** (`/admin/engines/service`), only for an oMLX engine whose base URL is on this
  machine:
  - who supervises oMLX (brew services or the `com.omlx.serve` launchd agent, probed), PID, port
    owner, plist and log paths
  - Start / Stop / Restart (user chose full control), each confirmed in place. Stop warns that
    oMLX stays down until it is started. Restart warns that requests in flight fail. After an
    action the page waits for oMLX to answer (start, restart) or stop answering (stop), up to
    60 s, and says which
  - host readings polled while open: CPU %, GPU %, memory used/total, disk used/total of the
    models volume, thermal state
  - log: the last 200 entries of `~/.omlx/logs/server.log` (or the supervisor's log when that is
    missing), filtered by minimum level and text, refreshed every 3 s; key-like strings masked
    server-side

## Non-goals / anti-goals

- No editing of `auth.*` through the settings editor: changing oMLX's main key would break the
  key gateway42 stores for the engine. Sub-keys have their own section.
- A sub-key's full value never reaches the browser after creation, and never reaches the log.
  The page names sub-keys by fingerprint (first 12 hex of SHA-256) and masked tail.
- No service actions for a remote engine (acting on a local process for a remote URL is wrong).
- No new audit log: every state change goes to `slog` with engine, action and target, as in
  phases 2-3.
- A slow or hung oMLX never holds up a page: tabs render a shell and load fragments.

## Approach

Native pages as in phases 1-3 (approach A of the parent spec). Code is ported from omlx-manager
rather than imported: `cfgsnap` (normalize/redact, diff, POST field mapping, restore plan,
editable/restart/risky/enum/parse) into `internal/omlx/config.go`; `sysmon`, `logtail` and the
supervisor probe/commands into a new `internal/host` package, with every external command
behind a swappable runner so tests never touch this Mac's launchd.

## Decided

- Snapshot table `omlx_config_snapshots(id, engine_name, label, kind 'auto'|'manual', taken_at,
  server_version, settings JSON)`. Auto snapshots beyond the newest 30 per engine are pruned.
- Sub-key create: gateway42 generates `omlx-` + 32 hex chars (oMLX does not mint keys).
  Rotate = create a new key with the same name, then delete the old one; the new key is shown once.
- Service actions run `brew services <verb> omlx` or `launchctl bootstrap|kickstart|bootout`
  exactly as omlx-manager's `serviceCommands`; at most one action at a time per engine.
- Host readings and the log are read on request (no background sampler); host readings are
  cached for 2 s, since `top -l 2` takes about a second.

## Left to the builder

Layout within the tabs (Org42 tokens, light and dark, no inline styles), wording of hints, and
exact polling intervals within the ranges above.
