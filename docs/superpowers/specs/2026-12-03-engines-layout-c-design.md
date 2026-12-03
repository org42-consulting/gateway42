# Engines page — layout C ("engine header")

Mockup: board "C · Engine header" on the design canvas
(https://claude.ai/artifact/JamQwGKYAhVSqCtYF3u1tS). Chosen 2026-12-03.

## Intent

The Service tab mixes three things (is oMLX up and how do I control it, how
is this Mac doing, what is the log saying) in one long column. Layout C pulls
the first — status and service controls — out of the tab into a header that
sits above every tab, and turns what is left into a grid. Nothing is removed.

## Goals

- Status and Start / Restart / Stop reachable from every Engines tab.
- The Service tab, renamed **Host & logs**, reads as three cards: This Mac,
  Supervisor, Server log.
- Org42. dark look as in the mockup: header on primary-container gradient,
  28 px cards, pill tabs and buttons.

## Non-goals / anti-goals

- No feature is dropped, no route changes: `/admin/engines/service` keeps its
  URL; only the tab label changes.
- The Overview tab keeps its full figures (the header shows only a summary).
- A slow `launchctl` probe must not delay the page: the header loads after it.

## The parts

1. **Engine header** (card above the view tabs, every tab). It replaces the
   current engine-pills row.
   - The engine pills (when there is more than one oMLX engine) and a state
     chip: Running / Not answering / Key rejected.
   - One line: `v0.8.4 · up 3d 7h · Homebrew service · port 8000`. The
     supervisor part shows only for a local engine.
   - KPIs: Active, Generation tok/s, Model memory %.
   - For a local engine with a supervisor: Start, Restart and Stop, with
     today's in-place confirm and flash message. Start, Restart and Stop are
     all shown. Start is disabled while oMLX answers. Restart and Stop are
     enabled whenever the supervisor is loaded, because a hung oMLX (loaded
     but not answering) is exactly when Restart is needed. The busy lock
     applies as today. The conflict and foreign-port warnings move here too.
   - A remote engine gets the header without the buttons.
   - Served as a fragment, `GET /admin/engines/{id}/header`, which joins the
     cached overview and (for a local engine) the service probe. It loads
     after the page and refreshes every 10 s. On the Overview tab the
     auto-refresh setting stays where it is.
2. **Host & logs tab**: a 12-column grid that collapses to one column on
   narrow screens.
   - **This Mac** (8 columns): CPU, GPU, Memory and Disk as tiles with a bar,
     the models path under Disk, and Thermal. Refreshes every 5 s as today.
   - **Supervisor** (4 columns): run by, label, pid, version, then Plist,
     Command and Output log, each with a copy button.
   - **Server log** (full width): a toolbar with the log path, search, Follow
     and Download. The level filter becomes a side list (All / Info and up /
     Warnings and up / Errors), each with the count of entries it would show
     for the current search, before the 200-line display cap.

## Calls I made (correct any)

- Header refresh every 10 s, not 5 s: it runs a `launchctl` probe for a local
  engine.
- The level counts respect the search text, so a count is exactly what
  clicking that level shows.
- The level side list is rendered inside the log fragment, so its counts
  refresh with the log every 3 s.
- Copy buttons use the Clipboard API. Where it is unavailable (plain HTTP on
  another host) the button hides.

## Left to the builder

CSS class names, and the exact responsive breakpoints.
