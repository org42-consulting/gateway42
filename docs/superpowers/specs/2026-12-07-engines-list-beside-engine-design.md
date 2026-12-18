# Engines page: list beside the engine

Status: approved 2026-12-07. Layout B chosen from a clickable mockup on 2026-12-07.
Layout superseded 2026-12-18: the list beside the engine became chips inside the engine card
(`2026-12-18-engines-chip-strip-design.md`).
Builds on `2026-12-03-engines-layout-c-design.md` and replaces its engine pills
and header figures.

## Why

The page is hard to navigate. It is not clear that what it shows concerns the
selected engine, and a system may have several engines. Today the engine's name
is a small pill under a generic title, the Engines tab is about all engines
while its neighbours are about one, and one engine's settings are split over
two tabs.

## Goals

- It is always clear which engine the page is about.
- Every engine is one click away, with its status in view.
- Tabs are only ever about the selected engine.
- Everything that can be set for an engine is in one place.

## Non-goals

- No new engine features or figures, and no change to how engines are stored.
- No page that compares engines side by side (that was layout A).
- No change to the dashboard.

## Layout

    Engines            +--------------------------------------------------+
    +--------------+   | studio  * Running        [Start][Restart][Stop]  |
    | studio       |   | oMLX 0.7.2 · This Mac · 127.0.0.1:8000 · up 3d   |
    | * Running    |   |--------------------------------------------------|
    +--------------+   | Overview  Models  Usage  Settings  Host & logs   |
      mtplx            +--------------------------------------------------+
      * Running        +--------------------------------------------------+
      lab-mini         | content of the tab                               |
      * Not answering  +--------------------------------------------------+
    [Add engine]
    [Test all]

### Engine list

- Shows every configured engine: name, type, status. The selected one is
  highlighted. It is shown with a single engine too.
- Choosing an engine keeps the current tab if that engine has it, else opens
  its Overview.
- With no engine in the address, the first in the list is selected. (Today it
  is the first oMLX engine.)
- Status comes from the probe cache, so a dead engine never delays the page.
  When the header refreshes, the selected engine's row takes the same status,
  so the two cannot disagree.
- **Add engine** opens the form in the content area, with no engine selected
  and no engine header.
- **Test all** is today's "Test saved engines".
- Below 1000px the list becomes a scrolling row above the engine.

### Engine header

- The engine's name is the page title (`h1`), in place of "Engine and Models
  overview". Beside it: status, version, where it runs, address, uptime.
- Name, address and tabs are in the first response. Status, version, uptime
  and the service controls load after it, as now.
- Start, Restart and Stop keep their rules, confirmation and warnings.
- The figures (active, generation, memory) leave the header. They are on
  Overview.

### Tabs

| Tab | oMLX | OpenAI-compatible |
|---|---|---|
| Overview | yes | yes |
| Models | yes | no |
| Usage | yes | no |
| Settings | yes | yes |
| Host & logs | only on this Mac | no |

- **Overview** loses its own status line, which the header now shows. When the
  engine is down or rejects the key, a notice says so and links to Settings.
- **Settings** replaces Engine Settings and the Engines tab. Its cards:
  Connection (name, type, base URL, API key, Save, Test connection); for oMLX
  also Server, Sub-keys, Snapshots and Maintenance; and last Remove, which asks
  for confirmation.
- Connection and Remove are in the first response, so a wrong address can be
  fixed while the engine is down. The oMLX cards load after it, as now.
- Links beside the cards jump to each one. They are hidden on narrow screens.
- The API key is never sent to the page. Left blank, the saved key is kept.

### Sidebar

- Engine names in the sidebar's status box become links to that engine.
- On the Engines page the box is hidden, because the list shows the same
  engines with the same status.

### No engines yet

The page shows the Add engine form, with no list and no engine header.

## Addresses

- Tab addresses stay as they are, including `/admin/engines/config` for
  Settings, which now also answers for OpenAI-compatible engines.
- `/admin/engines/add` is new.
- `/admin/engines/manage` redirects to `/admin/engines`, so old links work.
- After adding: the new engine's Overview. After saving: that engine's
  Settings. After removing or Test all: `/admin/engines`. After an error: the
  form it came from.

## Approaches

- **A, list then engine:** a page of all engines, then a page per engine.
  Clearest split and full width, but an extra click, even with one engine.
- **B, list beside engine (chosen):** switching takes one click and the list
  stays in view. The content is about a quarter narrower, and there is no
  comparison of load across engines.

A was recommended; the user picked B after using the mockup.

## Calls made while writing this

The mockup did not show these, or showed them differently:

- The sidebar's engine box is hidden on this page, to avoid two lists.
- Test all sits under Add engine.
- Start stays next to Restart and Stop.
- Addresses do not change, though `/config` now serves a tab called Settings.

## Checks

- Tests cover the list and its selection, keeping the tab on a switch, the tabs
  per engine type, Settings for both types and with the engine down, the
  redirects, and the empty state.
- The stored API key never appears in a response.
- Browser check in light and dark, at desktop and phone width, with a running
  engine, a stopped one and no engines. Wide tables scroll inside their card.
- Help page and README describe the new page.

## Left to the builder

Template and handler structure, class names, exact spacing. Use the existing
tokens, cards and buttons.
