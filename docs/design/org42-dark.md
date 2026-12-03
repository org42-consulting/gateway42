# Gateway42. — Org42. dark design

Gateway42.'s admin console uses the dark theme of the Org42. design system, the
same tokens as org42.net in dark mode, so the product reads as part of the
Org42. family.

- **Mockup canvas:** https://claude.ai/artifact/5A9GVeGGrjpcn4vtLbR2GF
  (artboards: *Dashboard — left sidebar* (chosen), *Dashboard — dark* (top-nav
  alternative), *Login — dark*, *Tokens & components*)
- **Design system:** Org42. (https://claude.ai/artifact/VtXVN9dxDX9htXkuWK8GBc)
- **Source of the tokens:** `assets/css/styles.css` in
  `org42-consulting/org42.net`, the `[data-theme="dark"]` block
- **Implementation:** `static/gateway42.css` (all styling), `templates/base.html`
  (shell), `templates/login.html`

## Decisions

1. **Left sidebar, no top bar.** The sidebar holds everything around the page:
   the brand (logo and tagline), navigation, engine status and the account row
   with Log out. A top pill nav, closer to the website, was mocked up and not
   chosen: the sidebar keeps the familiar layout and keeps engine health always
   in view. Below 900px the sidebar becomes a top block with the nav in one
   scrolling row and the engine box hidden.
2. **Logo goes solid white**, as the org42.net logo does in dark mode
   (`filter: brightness(0) invert(1) opacity(.9)`). This replaced the
   `#logo-lift` colour-matrix filter.
3. **Flat tonal panels.** Cards are `surface-container` with 28px corners and
   no border, blur or glow; separation comes from tone, then `outline-variant`
   hairlines.
4. **Pills everywhere you click.** Buttons, nav links, chips, the usage window
   switcher and pagination are all full-radius pills.
5. **One accent.** Dusty rose (`secondary`) marks the active nav item (on
   `secondary-container`), emphasised words and quotas at 80% or more.
   Ice blue (`primary`) carries links, data bars and focus rings.
6. **Status stays in the brand.** Online is `tertiary` teal, offline and errors
   are `error`. Logs add one extension, `--gw-warn` sand `#E6C07B`, so 4xx can be
   told from 5xx by lightness as well as hue.
7. **Poppins** replaces Mulish: 300 for display text, 500 for titles and labels,
   uppercase only on small labels and table heads.

## Tokens

| Token | Hex | Used for | Replaced |
|---|---|---|---|
| `surface` | `#0B1622` | page ground (with rose and navy colour fields) | `#0c4a6e` |
| `surface-container-low` | `#0F1C2B` | sidebar, inputs, status bars | `rgba(0,0,0,.4–.55)` |
| `surface-container` | `#152433` | cards, engine box | `rgba(255,255,255,.06)` |
| `surface-container-high` | `#1C2E3E` | row hover, neutral buttons | — |
| `surface-container-highest` | `#243848` | bar tracks | `rgba(255,255,255,.07)` |
| `outline` / `outline-variant` | `#4A6070` / `#1E3044` | control borders / hairlines | `rgba(255,255,255,.1–.25)` |
| `on-surface` / `on-surface-variant` | `#D8E4EC` / `#7A9EB0` | text / muted text | `rgba(255,255,255,.9 / .55)` |
| `primary` | `#85BDCF` | links, bars, focus | `#00b4d8` |
| `primary-container` / `on-` | `#0D3254` / `#B9D9E0` | filled buttons, current page button | `#00b4d8` |
| `secondary` | `#D4818B` | accent, quota warning | `#00b4d8` (active nav) |
| `secondary-container` / `on-` | `#5C0D1B` / `#F4D7DA` | active nav pill, warning button, danger card tint | — |
| `tertiary` / `tertiary-container` | `#5DCEC7` / `#1E4552` | online, active badge, success flash | `#4ade80` |
| `error` / `error-container` | `#FFB4AB` / `#93000A` | offline, errors / destructive button | `#f87171` / `rgba(220,38,38,.75)` |

Shapes: 8 / 12 / 20 / 28px and full. Motion: 200ms on `cubic-bezier(0.2, 0, 0, 1)`.

8. **Dashboard header and key figures.** The dashboard opens with the
   org42.net hero pattern (eyebrow, light headline with one rose phrase, a
   one-line summary) and four tiles on `surface-container-highest`: requests,
   tokens, engines online and active clients. They come from
   `buildDashboardSummary` (`internal/web/dashboard_summary.go`), which uses only data the
   handler already loads. When usage can't be read, the tiles show a dash, not
   a zero. The tiles run 4 across, else 2 × 2 (never 3 + 1), and 1 column on
   phones; the engine tile's note turns `error` when an engine is down.
