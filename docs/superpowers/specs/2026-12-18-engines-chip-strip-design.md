# Engines page: engine chips inside the engine card

Status: approved 2026-12-18. Mockup C ("Engine chips with a short status") from a
clickable canvas, chosen over B (tiles stacked above the card). Replaces the Layout
of `2026-12-07-engines-list-beside-engine-design.md`; that spec's goals stand.

## Why

The engine list is a 210 px column beside the engine, 234 px with its gap, on every
tab. It takes that width from the engine's own content: the models table, the usage
charts, the settings.

## Goals

- The engine's content gets the full content width.
- Every engine stays one click away with its status in view, now in words.
- It stays clear which engine the page is about.

## Non-goals

- No new engine figures: the status words are the ones the Dashboard already shows.
- No change to the tabs, the header's service controls or the sidebar.
- No change to how engines are added, tested or removed on the server.

## Approaches

- **A · Chips in the engine card**, one line each (name, type, a state dot): the most
  compact, but the status is a dot only.
- **B · Tiles stacked above the card**: name, place and a status line per engine.
  The most to read, but about 100 px taller, and the selected engine's name shows twice.
- **C · A with B's status line on each chip**: chosen. It keeps A's footprint and
  shows B's status at a glance.

## Design

    +----------------------------------------------------------------------------------+
    | ENGINES  (● studio oMLX               ) (● lab-server OpenAI-compatible)  Test all [Add engine] |
    |            Running · 2 models · 38.0 GiB    Not answering since 10:02             |
    |----------------------------------------------------------------------------------|
    | studio   ● Running                                           [>] [@] [#]          |
    | oMLX · This Mac · 127.0.0.1:8000                                                  |
    | Overview   Models   Usage   Settings   Host & logs                               |
    +----------------------------------------------------------------------------------+
      (the tab's content, full width)

- **Place.** The chips are the first row of the engine card (`section.card.eng-head`),
  above the engine's name. The side column, its heading and the grid that held it go.
- **Chip.** A link to that engine on the current tab (the same address the list used).
  The selected engine has `aria-current="true"`. Line one is the name, then the type
  label in small type. Line two is the status line. A state dot comes before both.
- **Status line.** The Dashboard's words for that engine (its engine card): the state
  text, then " · " and the detail when there is one. Examples: "Running · 2 models ·
  38.0 GiB", "Running · flux2-klein-4b", "Not answering since 10:02", "Starting since
  10:02", "Stopped by the admin", "Key rejected". The mockup said "2 models in memory".
  The Dashboard's words were kept so one engine reads the same on both pages.
- **Dot.** running: `--md-tertiary`; down: `--md-error`; auth and starting:
  `--gw-warn`; stopped and unknown: `--md-outline`.
- **Where the status comes from.** The monitor's latest check (every 15 s by
  default), as on the Dashboard. An engine the monitor has not read yet shows
  "unknown" and "Checking…". That covers no monitor, no check yet, and an engine just
  added.
- **Kept current.** The header refresh (every 10 s) already sends every engine's
  state for the list. It now sends the state and the status line, and the page updates
  the chips.
- **The header and the selected engine's chip always agree.** The header reads its
  engine live. When that reading says the engine answers and the chip says it does
  not, or the other way round, the chip takes the header's word with no detail:
  "Running", "Key rejected" or "Not answering". A chip that says the engine is down,
  stopped or starting keeps its words while the live reading is down, because they
  say more. While a start or a model switch runs, the chip says "Starting…" or
  "Switching…".
- **Test all and Add engine** sit at the right end of the row. On the add page, Add
  engine is marked `aria-current="page"`.
- **Add page.** When engines exist, the chips sit in an engine card of their own above
  "Add an engine", so they are always in the same place. With no engine at all, the
  add page is as today, with no chips.
- **Removing an engine.** Only on its Settings tab, with the Remove card that is
  already there. The trash button on each list row goes. The remove handler keeps its
  `selected` field, though no page sends it any more.
- **Narrow screens.** The chips wrap onto more rows. A chip is never wider than the
  card, and a long name wraps inside it. There is no sideways-scrolling list.
- **Keyboard.** Chips are links in page order. The focus ring sits just outside the
  chip, inside the row's padding, so the card's `overflow: hidden` does not clip it.
- **Look, from mockup C.**
  - The row: padding 12px 20px, gap 8px, wraps. Bottom border 1px of on-surface at
    18%, background on-surface at 5%, and no border when it is the card's only row.
  - The "Engines" label: .75rem, uppercase, letter-spacing .08em, opacity .75, 6px
    right margin.
  - A chip: min-height 52px, padding 6px 20px 6px 14px, gap 10px, radius
    `--shape-full`, border 1px of on-surface at 22%, transparent background, text
    inherits colour, line height 1.25. Hover: on-surface at 8%. Selected:
    `--md-primary-container` with `--md-on-primary-container` and no visible border.
  - The text: the name in weight 500. The type label .75rem, weight 400, opacity .8,
    4px left margin. The status line .75rem, opacity .8.
  - The dot: 8px.

## Left to the builder

Class names, Go names, and how the tests are laid out, within the plan's interfaces.
