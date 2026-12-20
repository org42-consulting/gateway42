# Engine updates from the Maintenance card

**Status:** approved 2026-12-20 (approach A), with daily checks on by default at the user's request.

## Why

The person who looks after the box has no way to see in gateway42 that an installed engine is out of
date, or to update it there. They asked for an option in the Maintenance card that checks daily
through Homebrew, and an **Update** button when Homebrew allows the update.

## Goals

- A switch, **Check for updates daily**, on by default, and a **Check now** button that works with the switch off.
- The card shows the installed version, the available one, and when the last good check was.
- **Update** installs the new version and restarts the engine, with progress in the card.

## Non-goals

- No automatic updates: an update starts only with a click.
- No dashboard alert or notification about new versions.
- No update checks for engines on another machine or not installed with Homebrew. Today only oMLX has
  a formula; mfluxible does not.
- No rollback to the old version.

## Anti-goals

- With the switch off, gateway42 never goes online for this by itself.
- A box without internet must not suffer from the default: one quiet failed attempt a day, shown only
  in the card, and nothing else in gateway42 waits for it.
- A failed check never reads as "up to date", and never raises an alert.
- A failed build never takes a working engine down.

## Approaches

- **A. One click (chosen).** Build in the background while the old version serves, then restart and
  check that the engine answers. Simple, and never half finished; the restart comes whenever the
  build ends.
- **B. Two steps.** Build, then offer "Restart to finish". The admin picks the moment, but the old
  version runs on until someone clicks.

## The design

### The card

| State | What it shows |
|-------|---------------|
| Not installed with Homebrew, or not on this Mac | One line saying so. No switch or buttons. |
| Homebrew gave no answer | "Couldn't ask Homebrew". Not the same as "not installed". |
| Never checked | Installed version, "not checked yet" |
| Up to date | `oMLX 0.8.7 · up to date · checked today 11:22` |
| Update available | `oMLX 0.8.7 → 0.8.8 available` and **Update** |
| Pinned or disabled | The new version and the reason there is no button |
| Check failed | "Couldn't check", the reason, and the time of the last good check |
| Updating | "Updating to 0.8.8, started 12:10. oMLX keeps running until the restart." |
| Ended | The new version and that the engine answers, or Homebrew's error |

**Update** uses the tab's in-place arming, not a browser dialog. The text beside it says that the
update can take a while, that the restart cuts off running requests and unloads models, and that
Homebrew may also upgrade packages the engine uses or that depend on it.

### The check

1. `brew update`, which refreshes the package lists for the whole Mac and upgrades no packages.
2. `brew outdated --json=v2 <formula>` for the available version.
3. `brew info --json=v2 <formula>` for whether it is pinned or disabled.

If step 1 fails, the check failed: the old lists cannot show that the engine is current.

The switch and the last result are stored per engine in the settings table, so they survive a
restart. A background task looks hourly for engines whose last attempt is at least 24 hours old. A
failed attempt counts, so an offline box tries once a day, not once an hour. An
engine that was never checked is due, so the first check runs shortly after gateway42 starts. Turning
the switch back on checks at once. Only a switch the admin turned off is stored as off; no stored
value means on.

### The update

1. Refuse if another check, update or service action is running. Look again at the installed version,
   and at pinned and disabled.
2. Note whether the engine is running and which service runs it.
3. Run `brew upgrade --yes --formula <formula>` in the background. `--yes` is needed because Homebrew
   asks for confirmation by default. Automatic cleanup is off, so the running version's files stay.
   Homebrew keeps the options the engine was installed with.
4. If the build fails, do not restart the engine; show the end of Homebrew's output.
5. If the engine was running, restart it through the service that ran it and wait for `/health`. If
   it was stopped, leave it stopped and say so.
6. Read the installed version again and store it. Success is claimed only when the version changed
   and, if it was restarted, the engine answers.

Start, Stop and Restart are refused for this engine during the update, with the reason. The monitor
is told the engine is starting only at step 5, so an outage during the build still raises an alert.

If gateway42 itself stops during a build, the build may be cut off and its progress is lost. After
the start, the card shows what Homebrew reports as installed.

### Access

The new routes need an admin session and the CSRF token, like the card's other actions. The formula
comes from the engine's kind, never from the request.

## My calls

- A build may take up to 2 hours before it is stopped and reported as failed.
- `brew update` may take up to 5 minutes.
- Old versions are left for Homebrew's own later cleanup.

## Testing

Tests use the existing fake `host.Runner`, so none touches this Mac's Homebrew: every card state, the
24-hour rule across restarts, offline, pinned, a failed build (no restart), a stopped engine (stays
stopped), actions refused during an update, and admin and CSRF checks. The check is then tried against
the real Homebrew. A real update can only be tried once a newer oMLX exists, and only with the user's
go-ahead, because it restarts the live engine.

## Left to the builder

Names, file layout, how the card polls for progress, and how the environment setting that turns off
cleanup reaches Homebrew (`host.Runner` takes none today). README and the help page are updated too.
