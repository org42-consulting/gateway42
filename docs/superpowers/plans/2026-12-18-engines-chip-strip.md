# Engines Chip Strip Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Replace the Engines page's engine list column with a row of engine chips at the top of the engine card. Each chip shows the engine's status in words.

**Architecture:**
- One template, `engine-strip`, renders the chips from `EnginesData.Engines`.
- Each chip's `State` and new `Brief` come from the monitor's latest check, through the Dashboard's `engineCard`.
- The header fragment's hidden list spans carry the same state and brief, corrected to agree with the header's live reading. The header script copies them into the chips.
- The side column, its CSS and its per-row remove forms go.

**Tech Stack:** Go, html/template, gorilla/mux, the inline script in `templates/engines.html`, `static/gateway42.css`, Go tests in `internal/web`.

**Spec:** `docs/superpowers/specs/2026-12-18-engines-chip-strip-design.md`

## Global Constraints

- Branch `feat/engines-chip-strip` from `main` (52770e3), in its own worktree.
  - The main checkout's uncommitted files are not this work, so never copy, commit, stash or revert them. They are the footer removal and the user's own radius edits in `static/gateway42.css` and `static/org42.css`.
- Do not edit `internal/web/tmpl_render_check_test.go`, which has uncommitted changes in the main checkout. Put new tests in `internal/web/engines_strip_test.go`.
- Templates have no `<style>` block and no `style` attribute (`static_css_test.go`).
- Tests never run real brew, launchctl or plutil. A test that serves a local engine's header sets `ws.runner = &svcRunner{}`.
- Tests never contact ports 4200, 8000 or 8420.
- The brief is exactly the Dashboard's words (`engineCard`). Never reword it for the strip.
- Every commit passes all four checks:
  - `gofmt -l .` prints nothing
  - `go vet ./...`
  - `golangci-lint run ./...` prints "0 issues."
  - `go test -race ./... -count=1`
- Commit messages end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.

## Review Focus

1. **Long engine name or brief on a narrow screen.** The chip never gets wider than the card, the name wraps inside it, and the page never scrolls sideways. Tested by Task 2, `TestEngineStripCSS`.
2. **No monitor check yet, or an engine added since the last one.** Its chip says "Checking…" with a grey dot, never blank or "Not answering". Tested by Task 2, `TestEngineStripBeforeFirstCheck`.
3. **The add page while engines exist.** The strip is there, "Add engine" is current and no chip is. Tested by Task 2, the add row of `TestEngineStripKeepsTheTab`, and `TestEngineStripOnTheAddPage`.
4. **An engine without an adapter selected** (Settings only, no header refresh). The strip still lists every engine. Tested by Task 2, `TestUnusableEngineKeepsTheStrip`.
5. **Keyboard focus on a chip inside the card's `overflow: hidden`.** The focus ring shows and is not clipped. Tested by Task 2, `TestEngineStripCSS` (the focus rule).

## Setup (before Task 1)

- [ ] Create the worktree.
  - With the native worktree tool, make sure the branch starts at `main`.
  - Otherwise run `git worktree add ../gateway42-chip-strip -b feat/engines-chip-strip main`. It sits outside the repository, so there is nothing to ignore.
  - Check: `git log -1 --format=%h` prints `52770e3`.
- [ ] Copy this plan and the spec into the worktree. In the main checkout they are untracked, at `docs/superpowers/plans/2026-12-18-engines-chip-strip.md` and `docs/superpowers/specs/2026-12-18-engines-chip-strip-design.md`. Commit them: `docs: engines chip strip spec and plan`.
- [ ] Baseline: the four checks pass on the untouched branch.

---

### Task 1: The header refresh sends each engine's state and brief

**Files:**
- Modify: `internal/web/dailycheck.go`: add `EngineCard.Brief`.
- Modify: `internal/web/engines_header.go`: add the chip types and functions below. `chipStates` replaces `listStates`.
- Modify: `templates/engines.html:197`: the header's hidden list spans.
- Test: `internal/web/dailycheck_test.go`, `internal/web/engines_header_test.go`

**Interfaces:**
- Produces:
  - `func (c EngineCard) Brief() string`: `StateText`, followed by `" · " + Detail` when `Detail != ""`.
  - `type ChipState struct { ID int; State, Brief string }`
  - `func (ws *Server) engineCards(now time.Time) map[int]EngineCard`:
    - returns `engineCard(e, now, time.Local)` for every `e` in `ws.monitor.Latest().Engines`, keyed by `e.Config.ID`
    - returns an empty map when `ws.monitor == nil`
  - `func chipFor(cards map[int]EngineCard, id int) ChipState`:
    - when the card exists, returns its `State` and `Brief()`
    - when it does not, returns `ChipState{id, "unknown", "Checking…"}`
  - `func (c ChipState) agreeWith(live omlx.State) ChipState`:
    - `live` is `omlx.StateRunning`, `omlx.StateAuth` or `omlx.StateDown`
    - the rules are the spec's "always agree" bullet; the test table below pins every case
  - `func (ws *Server) chipStates(o omlx.Overview, now time.Time) []ChipState`:
    - returns `chipFor` for each engine, in `ws.engines.Configs()` order
    - the chip for `o.EngineID` gets `.agreeWith(o.State)`
  - `HeaderView.List` becomes `[]ChipState`.
  - While `v.Starting() != ""`, the selected engine's chip is `State: "starting"` and `Brief: v.Starting() + "…"`.

- [ ] **Step 1: Write the failing tests**

```go
// dailycheck_test.go
func TestEngineCardBrief(t *testing.T) {
	for _, c := range []struct {
		card EngineCard
		want string
	}{
		{EngineCard{StateText: "Running", Detail: "2 models · 38.0 GiB"}, "Running · 2 models · 38.0 GiB"},
		{EngineCard{StateText: "Running", Detail: "flux2-klein-4b"}, "Running · flux2-klein-4b"},
		{EngineCard{StateText: "Not answering since 10:02"}, "Not answering since 10:02"},
	} {
		if got := c.card.Brief(); got != c.want {
			t.Errorf("%+v: %q, want %q", c.card, got, c.want)
		}
	}
}

// engines_header_test.go
func TestChipAgreesWithLiveReading(t *testing.T) {
	run, auth, down := omlx.StateRunning, omlx.StateAuth, omlx.StateDown
	for _, c := range []struct {
		chip       ChipState
		live       omlx.State
		state, brf string
	}{
		{ChipState{1, "running", "Running · 2 models · 38.0 GiB"}, run, "running", "Running · 2 models · 38.0 GiB"},
		{ChipState{1, "running", "Running · 2 models · 38.0 GiB"}, down, "down", "Not answering"},
		{ChipState{1, "unknown", "Checking…"}, down, "down", "Not answering"},
		{ChipState{1, "down", "Not answering since 10:02"}, down, "down", "Not answering since 10:02"},
		{ChipState{1, "stopped", "Stopped by the admin"}, down, "stopped", "Stopped by the admin"},
		{ChipState{1, "starting", "Starting since 10:02"}, down, "starting", "Starting since 10:02"},
		{ChipState{1, "down", "Not answering since 10:02"}, run, "running", "Running"},
		{ChipState{1, "unknown", "Checking…"}, run, "running", "Running"},
		{ChipState{1, "running", "Running"}, auth, "auth", "Key rejected"},
		{ChipState{1, "auth", "Key rejected"}, auth, "auth", "Key rejected"},
	} {
		if got := c.chip.agreeWith(c.live); got.State != c.state || got.Brief != c.brf || got.ID != 1 {
			t.Errorf("%+v live %s: %+v, want %s %q", c.chip, c.live, got, c.state, c.brf)
		}
	}
}

func TestChipForUnreadEngine(t *testing.T) {
	if got := chipFor(map[int]EngineCard{}, 3); got != (ChipState{3, "unknown", "Checking…"}) {
		t.Errorf("unread engine: %+v", got)
	}
}
```

`TestEngineHeaderCarriesEveryBrief` (engines_header_test.go):
- Setup:
  - `withTestDB`, `withSessionStore`, `initTemplates`
  - `withLiveEngines(t, newLiveOMLX(t))`: engine 1 "studio" is a local oMLX that answers; engine 2 "cloud" is OpenAI-compatible
  - `ws, r := oneServer(t)` and `ws.runner = &svcRunner{}`
  - `b := newMonBox()`, then `b.cfgs = engineReg.Configs()`
  - `b.readings`:
    - engine 1: `{State: "running", Models: 2, MemUsed: 38 * gib, MemCeiling: 96 * gib, Pressure: "ok"}`
    - engine 2: `{State: "down", Active: -1, Waiting: -1, MemUsed: -1, MemCeiling: -1, Models: -1}`
  - `m := b.monitor()`, `ws.monitor = m`, `b.tick(m, 1)`
- Request: `GET /admin/engines/1/header`.
- The body contains `data-list-engine="1" data-state="running">Running · 2 models · 38.0 GiB</span>`.
- The body contains `data-list-engine="2" data-state="down">Not answering since `.

Update two existing assertions:
- `TestEngineHeaderLocalRunning`: replace `data-list-engine="1" data-state="online"` with `data-list-engine="1" data-state="running">Running</span>`.
- `TestEngineHeaderDownKeepsRestart`: replace `data-list-engine="1" data-state="offline"` with `data-list-engine="1" data-state="down">Not answering</span>`.

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/web -run 'TestEngineCardBrief|TestChipAgreesWithLiveReading|TestChipForUnreadEngine|TestEngineHeader' -count=1`
Expected: FAIL. The build fails on undefined `Brief`, `ChipState`, `chipFor` and `agreeWith`.

- [ ] **Step 3: Implement the interfaces above.** In `templates/engines.html:197`, the header's spans become:

```
{{range .List}}<span hidden data-list-engine="{{.ID}}" data-state="{{.State}}">{{.Brief}}</span>{{end}}
```

Until Task 2, the old list's dots go grey whenever the header refreshes, because its CSS knows only online and offline. Task 2 replaces that list.

- [ ] **Step 4: Run them to verify they pass**

Run: the Step 2 command. Expected: PASS. Then run the four checks. Expected: all clean.

- [ ] **Step 5: Commit**

```bash
git add internal/web/dailycheck.go internal/web/engines_header.go templates/engines.html internal/web/dailycheck_test.go internal/web/engines_header_test.go
git commit -m "engines: the header refresh sends each engine's state and brief"
```

---

### Task 2: The chip strip replaces the engine list

**Files:**
- Modify: `templates/engines.html`:
  - the `content` block, lines 10-44
  - `engine-page`, line 49: the strip becomes the card's first child
  - `engine-add`, lines 92-98
  - delete the now unused `engine-state` and `icon-trash` defines
  - the header script, lines 1384-1411
- Modify: `internal/web/engines_page.go`:
  - add `EngineItem.Brief string`
  - change `EngineItem.State`'s comment to the chip states
  - set both from `chipFor(ws.engineCards(time.Now()), c.ID)` in the config loop
  - delete the `NavEngines` loop (lines 140-146)
- Modify: `static/gateway42.css`:
  - delete the "Engines page: the engine list beside the selected engine" block, from `.eng-layout` through its `@media (max-width: 1000px)`, but keep `.eng-add-h`
  - in the focus rule, change `.view-tab:focus-visible, .eng-item:focus-visible` to `.view-tab:focus-visible`
  - add the strip rules
- Create: `internal/web/engines_strip_test.go`
- Modify: `internal/web/engines_manage_test.go`:
  - delete `engineList`, `TestEngineListKeepsTheTab` and `TestEngineListRemoves`
  - on line 203, change `class="eng-list"` to `class="eng-strip"`

**Interfaces:**
- Consumes: `engineCards`, `chipFor` and `ChipState` (Task 1).
- Produces:
  - the template `engine-strip`, which takes `EnginesData`
  - `EngineItem.Brief`
  - `EngineItem.State` with the chip states: running, down, auth, starting, stopped or unknown

The markup is fixed here because the tests match it:

```
{{define "engine-strip"}}
<nav class="eng-strip" aria-labelledby="eng-strip-h">
    <span class="eng-strip-h" id="eng-strip-h">Engines</span>
    {{range .Engines}}
    <a href="{{.Href}}" class="eng-chip" data-engine="{{.ID}}" data-state="{{.State}}"{{if eq .ID $.Selected}} aria-current="true"{{end}}>
        <span class="eng-chip-dot" aria-hidden="true"></span>
        <span class="eng-chip-text"><span class="eng-chip-name">{{.Name}} <small>{{.TypeLabel}}</small></span><span class="eng-chip-brief">{{.Brief}}</span></span>
    </a>
    {{end}}
    <span class="eng-strip-acts">
        <a href="/admin/engine-test" class="btn btn-text btn-small" title="Checks that every engine answers">Test all</a>
        <a href="/admin/engines/add" class="btn btn-outline btn-small"{{if eq .Tab "add"}} aria-current="page"{{end}}>Add engine</a>
    </span>
</nav>
{{end}}
```

Where the strip goes:
- `content` becomes `{{if .Engines}}<div class="eng-main">…the same add/page switch…</div>{{else}}{{template "engine-add" .}}{{end}}`. Keep `.eng-main`, because `.eng-main:has(.ov-notice) .eh-key-note` needs it.
- In `engine-page`, the strip is the first child of `section.card.eng-head`.
- In `engine-add`, when `.Engines` is set, `<section class="card eng-head" aria-label="Engines">{{template "engine-strip" .}}</section>` comes before the `h1`.

Script changes:
- The scroll-into-view loop selects only `.view-tab[aria-current]` and calls `closest('.view-tabs')`.
- The list update finds `.eng-chip[data-engine="…"]`, sets `dataset.state`, and writes the span's text into `.eng-chip-brief`. Keep the `if (!item) return`.

CSS: use the spec's "Look, from mockup C" values, plus these rules:
- `.eng-chip`: `max-width: 100%; min-width: 0; text-decoration: none; color: inherit`
- `.eng-chip-text`: a column, gap 1px
- `.eng-chip-name`: `overflow-wrap: anywhere`
- `.eng-strip:last-child`: `border-bottom: 0`
- `.eng-strip-acts`: `display: flex; gap: 8px; margin-left: auto`
- `.eng-chip:focus-visible`: `outline: 2px solid currentColor; outline-offset: 2px`
- dot colours by `.eng-chip[data-state="…"] .eng-chip-dot`, as the spec's Dot bullet

- [ ] **Step 1: Write the failing tests** in `engines_strip_test.go`, with `func engineStrip(body string) string { return between(body, `class="eng-strip"`, `</nav>`) }`.
  - `TestEngineStripKeepsTheTab` is `TestEngineListKeepsTheTab` moved here.
    - It has the same six cases and assertions, read through `engineStrip`.
    - The `/admin/engines/add` row also wants `href="/admin/engines/add" class="btn btn-outline btn-small" aria-current="page"` in the strip.
  - `TestEngineStripSitsInTheEngineCard`, for `/admin/engines?engine=1` and `/admin/engines/config?engine=2`:
    - `between(body, `<section class="card eng-head"`, `class="eng-head-top"`)` contains `class="eng-strip"`
    - the body contains none of `eng-layout`, `eng-side`, `eng-list` or `eng-item`
  - `TestEngineStripOnTheAddPage`, for `/admin/engines/add`:
    - `class="eng-strip"` comes before `Add an engine</h1>`
    - the strip has no `aria-current="true"`
  - `TestEngineStripHasNoRemoveButtons`, for `/admin/engines?engine=2` and `/admin/engines/add`: the strip contains neither `engine-remove` nor `name="selected"`.
  - `TestEngineStripShowsEachBrief`:
    - Setup: `enginesSetup(t)`, `ws, r := oneServer(t)`, and the monitor from Task 1's `TestEngineHeaderCarriesEveryBrief`.
    - The strip for `GET /admin/engines` contains:
      - `data-engine="1" data-state="running"`
      - `studio <small>oMLX</small>`
      - `>Running · 2 models · 38.0 GiB</span>`
      - `data-engine="2" data-state="down"`
      - `cloud <small>OpenAI-compatible</small>`
      - `>Not answering since `
  - `TestEngineStripBeforeFirstCheck`: `enginesSetup(t)` with no monitor.
    - `strings.Count(strip, `data-state="unknown"`) == 2`
    - `strings.Count(strip, `>Checking…</span>`) == 2`
  - `TestUnusableEngineKeepsTheStrip`: the setup of `TestUnusableEngineKeepsSettings` (engine 3 "old", with no adapter). The strip for `/admin/engines/config?engine=3` holds `data-engine="3"` with `aria-current="true"`, and `>old <small>`.
  - `TestEngineStripCSS` reads `static/gateway42.css` with `fs.ReadFile(staticFS, …)`, and takes a rule body as `between(css, sel+" {", "}")`.
    - These selectors have a rule: `.eng-strip`, `.eng-chip`, `.eng-chip-brief`, `.eng-chip:focus-visible`.
    - `.eng-strip` has `flex-wrap: wrap`.
    - `.eng-chip` has `max-width: 100%`.
    - `.eng-chip-name` has `overflow-wrap: anywhere`.
    - `.eng-chip:focus-visible` has `outline-offset: 2px`.
    - None of `.eng-layout`, `.eng-side`, `.eng-list`, `.eng-row`, `.eng-item` or `.eng-remove` appears.
  - `TestEnginePageScriptUpdatesChips`: the body of `GET /admin/engines?engine=1` contains `.eng-chip[data-engine="` and `.eng-chip-brief`, and does not contain `.eng-item`.

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/web -run 'TestEngineStrip|TestUnusableEngineKeepsTheStrip|TestEnginePageScriptUpdatesChips|TestEngineAddPage' -count=1`
Expected: FAIL, because there is no strip yet.

- [ ] **Step 3: Implement** the markup, placement, page data, script and CSS above. Then delete the old list's tests from `engines_manage_test.go`.

- [ ] **Step 4: Run them to verify they pass**

Run: the Step 2 command. Expected: PASS.
Then run: `grep -rn -E 'eng-(layout|side|list|row|item|remove)|engine-state"|icon-trash' templates static internal`. Expected: no output.
Then run the four checks. Expected: all clean.

- [ ] **Step 5: Commit**

```bash
git add templates/engines.html internal/web/engines_page.go static/gateway42.css internal/web/engines_strip_test.go internal/web/engines_manage_test.go
git commit -m "engines: the engine chips sit in the engine card, each with its status"
```

---

### Task 3: The docs describe chips, not a list

**Files:**
- Modify: `templates/help.html`: the first paragraph of the "Engines &amp; Models" section.
- Modify: `README.md`: the first sentence under "### Engine Management (Engines & Models page)".
- Modify the code comments:
  - `templates/engines.html:1-5`
  - `internal/web/engines_page.go:22-23`
  - `internal/web/engines_header.go:14-17`: change "for the engine list" to "for the engine chips"
- Modify: `docs/superpowers/specs/2026-12-07-engines-list-beside-engine-design.md:3`: add a status line.
- Test: `internal/web/engines_strip_test.go`

The new text, exactly:
- **Help:** "The Engines &amp; Models page shows every inference engine as a chip across the top of the engine card, with its status in a few words, as on the Dashboard. Pick one to open it: everything below the chips is about that engine." The paragraph's remaining two sentences stay.
- **README:** "The Engines & Models page shows every engine as a chip across the top of the engine card, with its status in a few words, as on the Dashboard; everything below the chips is about the selected engine. You can:"
- **`engines_page.go`:** "The engines are chips at the top of the selected engine's card; every tab is about that engine (docs/superpowers/specs/2026-12-18-engines-chip-strip-design.md)."
- **Old spec, a new line under its Status:** "Layout superseded 2026-12-18: the list beside the engine became chips inside the engine card (`2026-12-18-engines-chip-strip-design.md`)."

- [ ] **Step 1: Write the failing test.** `TestHelpSaysChips` requests `serveEngines(t, adminGet(t, "/admin/help"))`. The body contains "as a chip across the top of the engine card" and does not contain "beside the list".
- [ ] **Step 2: Run it.** Command: `go test ./internal/web -run TestHelpSaysChips -count=1`. Expected: FAIL.
- [ ] **Step 3: Make the edits above.**
- [ ] **Step 4: Verify.**
  - The Step 2 command: expected PASS.
  - `grep -rn -E 'beside the list|list of engines stands beside|the list of engines, and beside' templates README.md internal`: expected no output.
  - The four checks: expected all clean.
- [ ] **Step 5: Commit**

```bash
git add templates/help.html README.md templates/engines.html internal/web/engines_page.go internal/web/engines_header.go docs/superpowers/specs/2026-12-07-engines-list-beside-engine-design.md internal/web/engines_strip_test.go
git commit -m "docs: the Engines page shows chips, not a list"
```

---

## Before merging (the user's step, not a task)

The main checkout's uncommitted `static/gateway42.css` changes include a radius edit on `.eng-item`, a rule this branch deletes. Merging into main in that checkout needs those changes committed or set aside first. That decision is the user's.
