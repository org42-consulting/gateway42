# oMLX Settings in Sections Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Lay out an oMLX engine's settings in oMLX's own sections, each collapsible, with plain names,
explanations and proper controls, and add Delete SSD cache to the Cache section.

**Architecture:** A gateway42-side table (`omlxLayout`) names every section and row; the existing
`buildConfigSections` lays the live settings out by it, falling back to Advanced for anything the
table does not name. The `config-body` fragment renders `<details>` sections; the tab's existing
script gains change counting, find, remembered open state and the SSD-cache action, which updates its
row in place instead of reloading the card.

**Tech Stack:** Go, html/template, gorilla/mux, inline JS in `templates/engines.html`, CSS in
`static/gateway42.css`; tests are Go tests in `internal/web` and `internal/omlx` (no browser runner:
markup and script are pinned by string checks).

**Spec:** `docs/superpowers/specs/2026-12-19-omlx-settings-sections-design.md`. Its section and row
table is the binding copy: names, paths, controls, options, units, placeholders and explanations are
transcribed from it, not re-worded.

## Global Constraints

- Work on branch `feat/omlx-settings-sections` in a worktree under `.claude/worktrees/` cut from
  `main`. The main checkout holds the user's own uncommitted edits to `static/gateway42.css` and
  `static/org42.css`: never copy or commit them.
- No new dependencies. No browser confirm dialogs: destructive buttons use `data-confirm` arming.
- Tests never contact a real oMLX, brew, launchctl or plutil, nor ports 4200, 8000 or 8420; oMLX is
  an `httptest` server (`configOMLX` in `engines_config_test.go`).
- Copy is sentence case and exactly as the spec writes it.
- Every task ends green on: `gofmt -l .` (prints nothing), `go vet ./...`, `golangci-lint run ./...`
  ("0 issues."), `go test -race ./... -count=1` (18 packages ok).
- Commit messages end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.

## Review Focus

1. A live value outside a dropdown's or choice's list (host `192.168.1.5`, provider `ddgs_custom`
   from an older list, idle timeout `7200`, a model no longer on the engine) stays selected, so a save
   of another setting never sends it. Pinned in Task 1 (`TestOptionKeepsCurrentValue`,
   `TestModelControl`).
2. A setting a newer oMLX adds appears at the end of Advanced under a tidied name instead of
   vanishing. Pinned in Task 1 (`TestUnknownSettingGoesLastInAdvanced`).
3. Emptying a value: null is sent only for the spec's clearable paths; everywhere else an empty value
   is still refused and nothing is written. Pinned in Task 1 (`TestClearableSendsNull`).
4. Unsaved edits survive Delete SSD cache: its success path updates the row and never reloads the
   card. Pinned in Task 3 (`TestSSDCacheScriptKeepsEdits`).
5. oMLX refusing the delete (409 while a Splash model is busy, 503) shows oMLX's reason in the card's
   message line and changes nothing else. Pinned in Task 3 (`TestClearSSDCacheBusy`).

---

### Task 1: The settings table, controls and saving

**Files:**
- Create: `internal/web/omlx_settings_layout.go`
- Create: `internal/web/omlx_settings_layout_test.go`
- Modify: `internal/web/engines_config.go` (types, `buildConfigSections`, `configChanges`,
  `configView`, `handleSaveConfig` message)
- Modify: `internal/omlx/config.go` (`enums`, `restartPaths`, `Risky`, new `Clearable`)
- Modify: `internal/omlx/config_test.go`, `internal/web/engines_config_test.go`
- Modify: `templates/engines.html:689-697` only as far as the renamed fields need (`.Name` →
  `.Title`, the `.Enum` loop → `.Options`); the real markup is Task 2's.

**Interfaces:**
- Produces, in `internal/web`:
  - `type ConfigOption struct{ Value, Label string; On bool }`
  - `type ConfigField struct { Path, ID, Label, Kind, Control, Hint, Unit, Placeholder, Value, Initial, Risky, Find string; Options []ConfigOption; Restart, Set bool }`
    — `Kind` as today (`bool|number|list|enum|text|secret`, the script's `data-kind`); `Control` is
    `switch|choice|select|model|number|text|secret`; `ID` is the path with `.` → `-`; `Find` is the
    lowercased name, hint, path and section title joined by spaces; `Initial` is the JSON the script
    compares against (for select, choice and model: the selected option's value). `Enum` is removed.
  - `type ConfigSection struct { ID, Title, Desc, Icon string; Fields []ConfigField; Restart bool }`
    — `Icon` is the SVG path `d` from mockup D; `Restart` is true when any field needs a restart.
  - `func buildConfigSections(flat omlx.Flat, models []string, modelsOK bool) []ConfigSection`
  - `func omlxSectionLinks() []ConfigSection` (ID and Title only, every section of the table, for the
    tab's left menu)
  - `func settingLabel(path string) string` (the table's name, else the tidied name)
  - `ConfigView` keeps its fields; `configView` now also reads `omlx.Models` and passes the IDs.
- Produces, in `internal/omlx`: `func Clearable(path string) bool`.

- [ ] **Step 1: Write the failing tests**

In `internal/web/omlx_settings_layout_test.go`, with a `fullSettings` constant: a trimmed oMLX 0.8.6
GET answer holding one value for every path in the spec's table plus `ui.language`,
`ui.dashboard_layout`, `auth.*` and `system.*`; and a helper `flatOf(t, js string) omlx.Flat`
(`json.Unmarshal`, then `omlx.Normalize`).

```go
func TestOMLXLayoutPathsAreEditable(t *testing.T) // every table row's Path has omlx.PostField ok
func TestConfigSectionsFollowOMLX(t *testing.T) {
	secs := buildConfigSections(flatOf(t, fullSettings), nil, true)
	// IDs in order: server model resources cache sampling apps markitdown websearch splash mcp usage network advanced
	// no field Path starts with "ui."; advanced's last field is "cache.gdn_sidecar_precision" (no fallback rows)
	// server's first field: Label "Listen on", Control "select", Restart true, Risky contains "locks out gateway42"
}
func TestUnknownSettingGoesLastInAdvanced(t *testing.T) // flat + "server.brand_new_knob": true → last advanced field Label "Brand new knob", Control "switch"
func TestSectionLeftOutWhenEmpty(t *testing.T)          // fullSettings without "usage" → no section ID "usage"
func TestOptionKeepsCurrentValue(t *testing.T) {
	// server.host "192.168.1.5" → an option {Value:"192.168.1.5", Label:"192.168.1.5", On:true}, Initial `"192.168.1.5"`
	// idle_timeout.idle_timeout_seconds 7200 → option {"7200","7200 seconds",On}; nil → option {"","Never",On}, Initial `""`
	// integrations.web_search_content_mode "weird" → choice gains {"weird","weird",On}
}
func TestModelControl(t *testing.T) {
	// models ["a","b"], claude_code.opus_model "gone" → options: {"","Not set"}, {"a","a"}, {"b","b"}, {"gone","gone (not on this server)",On}
	// modelsOK false → Control "text"
}
func TestClearableSendsNull(t *testing.T) {
	// configChanges({"claude_code.opus_model":"a"}, {"claude_code.opus_model":""}) → body has key "claude_code_opus_model" with nil
	// current nil + "" → empty body, no error
	// {"sampling.max_tokens":""} → error, nothing in body
}
func TestNewEnumsRefused(t *testing.T) // configChanges: server.burst_decode_mode "turbo" → error; server.log_level "trace" → ok
```

In `internal/omlx/config_test.go`, extend the restart test: `NeedsRestart` is true for
`memory.prefill_memory_guard`, `cache.hot_cache_only`, `cache.ane_compile_cache`; add
`TestClearable` (true for the spec's 16 paths, false for `sampling.max_tokens` and `server.host`).

In `internal/web/engines_config_test.go`: `TestConfigSaveNamesRestart` asserts the message contains
`Port takes effect after a restart` instead of `server.port`; `TestConfigBodyGroupsAndFlags` asserts
`>Server<`, `>Generation defaults<` and `locks out` instead of `>server<`, `>sampling<`, `lock you`.

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/web/ ./internal/omlx/ -run 'OMLXLayout|ConfigSections|UnknownSetting|SectionLeftOut|OptionKeeps|ModelControl|Clearable|NewEnums|Restart|ConfigBodyGroups|ConfigSaveNames' -count=1`
Expected: FAIL (build errors: undefined `buildConfigSections` signature, `omlxLayout`, `Clearable`).

- [ ] **Step 3: Implement**

- `omlx_settings_layout.go`: unexported `settingSpec{Path, Label, Hint, Control, Unit, Placeholder string; Options []ConfigOption}`
  and `sectionSpec{ID, Title, Desc, Icon string; Rows []settingSpec}`; `var omlxLayout = []sectionSpec{…}`
  transcribed from the spec's table in order (Control `""` = from its value);
  `var omlxHidden = map[string]bool{"ui.language": true, "ui.dashboard_layout": true}`;
  `tidyLabel(path)`: last segment, `_` → space, first letter upper.
- `buildConfigSections`: walk `omlxLayout`, emit a row for each spec path present and editable
  (`editablePath`); collect editable paths not in the table and not hidden, sort them, append them to
  Advanced with tidied names; drop sections with no rows. Control from the row spec, else from
  `fieldKind` (`bool`→switch, `number`→number, `enum`→select with `omlx.Enum` values, `secret`→secret,
  else text). A `model` row with `!modelsOK` becomes text. Select, choice and model options get the
  current value appended (label: the value; for idle timeout "<n> seconds"; for model
  "<id> (not on this server)") when no option matches, and exactly one option has `On`.
- `configChanges`: for `omlx.Clearable(path)` with a blank input, put `nil` in the body (skip when the
  current value is already nil); everything else as today.
- `omlx/config.go`: `enums["server.log_level"]` gains `trace` (first); `enums` gains `server.sse_keepalive_mode`,
  `server.burst_decode_mode`, `scheduler.prefill_priority`, `claude_code.mode`,
  `integrations.splash_kv_format` (the spec's lists); `restartPaths` gains the three paths; `Risky`
  wording from the spec; `Clearable` over the spec's 16 paths.
- `handleSaveConfig`: name restart settings with `settingLabel`.
- `configView`: `ms, err := omlx.Models(…)`; pass the model IDs and `err == nil`.
- Template: the two field renames only.

- [ ] **Step 4: Run the tests to verify they pass**

Run: the Step 2 command. Expected: PASS. Then the four Global Constraints checks. Expected: clean, 18 ok.

- [ ] **Step 5: Commit**

```bash
git add internal/web/omlx_settings_layout.go internal/web/omlx_settings_layout_test.go internal/web/engines_config.go internal/web/engines_config_test.go internal/omlx/config.go internal/omlx/config_test.go templates/engines.html
git commit -m "feat(omlx): lay settings out in oMLX's sections, with names, controls and clearable values"
```

---

### Task 2: Collapsible sections, rows, find and the save bar

**Files:**
- Modify: `templates/engines.html` (`config-body`, `settings-tab` nav, the Settings tab script at
  about lines 1230-1360)
- Modify: `static/gateway42.css` (add `.os-*` rules from mockup D; delete `.cfg-filter`,
  `.cfg-section`, `.cfg-grid`, `.cfg-field*`, `.cfg-label`, `.cfg-badge`, `.cfg-risky`,
  `.cfg-actions`, which nothing uses any more)
- Modify: `internal/web/pages.go` (template func `"omlxSections": omlxSectionLinks`)
- Modify: `templates/help.html:145`, `README.md:235-243`
- Test: `internal/web/engines_config_test.go` (`configOMLX` gains `models string`, served on
  `GET /v1/models/status`; empty keeps today's answer), new `internal/web/omlx_settings_view_test.go`

**Interfaces:**
- Consumes: Task 1's `ConfigSection`, `ConfigField`, `ConfigOption`, `omlxSectionLinks()`.
- Produces (markup Task 3's script and tests rely on): sections
  `<details class="os-sec" id="os-{{.ID}}" data-section="{{.ID}}">` with
  `<summary class="os-head">`; rows `<div class="os-row" data-key="{{.Path}}" data-find="{{.Find}}">`;
  the section pill `<span class="os-pill" hidden>`; the bar
  `<div class="os-save" hidden>` holding `data-cact="discard"` and `data-cact="save"`; the find box
  `<input type="search" id="os-find">`; `data-osall="open|close"` buttons; menu links
  `<a href="#os-{{.ID}}" data-os-open="{{.ID}}">`.

- [ ] **Step 1: Write the failing tests** (`omlx_settings_view_test.go`, using `configSetup`, with
  `configSettings` extended by `memory.memory_guard_tier`, `integrations.splash_max_memory_gb` and
  `claude_code.opus_model`, and `c.models = {"models":[{"id":"a"},{"id":"b"}]}`)

```go
func TestConfigSectionsAreDetails(t *testing.T)   // `<details class="os-sec" id="os-server" data-section="server">`; no `<details class="os-sec" open`; `<summary class="os-head">`
func TestConfigRowShowsNameNotCode(t *testing.T)  // server.port row: `>Port</label>`, "The engine&#39;s connection above must use the same port.", data-find contains "server.port"; no "<code>port</code>"
func TestConfigSwitchIsCheckbox(t *testing.T)     // cache.enabled row: `type="checkbox" role="switch"`, `checked`
func TestConfigChoiceIsRadios(t *testing.T)       // memory.memory_guard_tier: `<fieldset` with 4 `type="radio"`, `value="balanced" checked`, aria-labelledby the name's id
func TestConfigRestartTag(t *testing.T)           // `<span class="os-tag">Restart</span>` in the server.port row and the server summary; "needs restart" gone
func TestConfigNumberHasUnit(t *testing.T)        // splash_max_memory_gb row: `<span class="os-unit">GB</span>`, placeholder="Auto"
func TestConfigModelDropdown(t *testing.T)        // claude_code.opus_model: <select …> with option values "", "a", "b"
func TestConfigToolsAndSaveBar(t *testing.T)      // id="os-find", data-osall="open", data-osall="close", `class="os-save" hidden`, data-cact="discard"; no `data-cact="save"` outside the bar
func TestSettingsNavListsSections(t *testing.T)   // oMLX settings tab shell: 13 data-os-open links, first "server"; none for an OpenAI-compatible engine
func TestConfigScriptSectionsAndFind(t *testing.T) // engines.html script: "gw42.omlx-open.", "localStorage", "case 'discard'", "input:checked", "No setting matches"
func TestConfigSectionsCSS(t *testing.T)          // gateway42.css: ".os-sec", ".os-switch", ".os-save" with "position: sticky", a max-width media rule giving ".os-row" one column, "prefers-reduced-motion"; no ".cfg-grid"
func TestHelpSaysSections(t *testing.T)           // help.html (white space collapsed) says "in oMLX's own sections"
```

`TestConfigCards` expects the first card title `oMLX settings`.

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/web/ -run 'ConfigSections|ConfigRow|ConfigSwitch|ConfigChoice|ConfigRestart|ConfigNumber|ConfigModel|ConfigTools|SettingsNav|ConfigScript|HelpSaysSections|ConfigCards' -count=1`
Expected: FAIL on the missing markup.

- [ ] **Step 3: Implement**

- `config-body`: the card per the spec's "The card" and "A row", controls per `.Control`, every
  control keeping `data-path`, `data-kind` and `data-initial` (on the `<fieldset>` for a choice).
  Labels: `<label for="os-f-{{.ID}}">` for inputs and selects; for a choice, the name is
  `<span id="os-n-{{.ID}}">` and the fieldset has `aria-labelledby="os-n-{{.ID}}"` (no legend). The intro line and the "No setting matches" line (`<p class="os-nomatch" hidden>`).
- `settings-tab` nav: the "oMLX settings" label (a link to `#set-server`) and
  `{{range omlxSections}}` links, inside the existing `{{if and .Engine.OMLX .Engine.Usable}}`.
- Script, inside the existing Settings-tab IIFE:
  - `changes()`: a `fieldset[data-path]` gives its `input:checked` value.
  - On `input`/`change`: recount `changes()`; per section set its pill text ("N changed") and
    `hidden`; toggle `is-changed` on rows; show the bar with "N unsaved change(s) · gateway42 takes a
    snapshot first" when N > 0.
  - Open state: on `toggle` of a section (not while finding) store the open IDs in
    `localStorage['gw42.omlx-open.' + id]`; after every `load()` re-open them.
  - Find (`#os-find`): the spec's "Find" behaviour, matching `data-find`.
  - `data-osall`: open or close every section and store it. `data-os-open` links: open the section,
    store it, let the anchor scroll.
  - `case 'discard'`: `load()`.
- CSS: mockup D's `.os-*` rules on the existing tokens; under 760 px a row is one column.
- `help.html:145` and the README paragraph: the settings are "in oMLX's own sections, each opening
  and closing, with plain names and explanations; Applications picks each coding tool's model from
  the engine's models".

- [ ] **Step 4: Run the tests to verify they pass**

Run: the Step 2 command, then the four checks. Expected: PASS, clean, 18 ok.

- [ ] **Step 5: Commit**

```bash
git add templates/engines.html templates/help.html README.md static/gateway42.css internal/web/pages.go internal/web/omlx_settings_view_test.go internal/web/engines_config_test.go
git commit -m "feat(web): oMLX settings in collapsible sections with find and a save bar"
```

---

### Task 3: Delete SSD cache

**Files:**
- Modify: `internal/omlx/config_client.go` (usage read and delete)
- Modify: `internal/web/engines_config.go` (`ConfigView.SSD`, `configView`, `handleConfigAction`)
- Modify: `internal/web/engines_models.go:304` (`actionResult` gains `Usage string \`json:"usage,omitempty"\``)
- Modify: `internal/web/server.go:229` (`{act:reload|clear-stats|clear-ssd-cache}`)
- Modify: `templates/engines.html` (the row in the Cache section; the script's action), `README.md`
- Test: `internal/web/engines_config_test.go` (extend `configOMLX`: `stats string` served on
  `GET /admin/api/stats`; `clearStatus int` and `clearBody string` answering
  `POST /admin/api/ssd-cache/clear`, default 200 and `{"status":"ok","total_deleted":3}`; the POST is
  still recorded in `writes`)

**Interfaces:**
- Consumes: Task 2's row markup (`os-row`, `data-find`) and the script's `armed`, `post`, `say`.
- Produces, in `internal/omlx`:
  - `type CacheUsage struct { SizeBytes int64 \`json:"total_size_bytes"\`; Files int \`json:"total_num_files"\`; MaxBytes int64 \`json:"disk_max_bytes"\`; Unavailable bool \`json:"ssd_cache_unavailable"\` }`
  - `func SSDCacheUsage(ctx context.Context, a *engine.OpenAICompatAdapter) (CacheUsage, error)` —
    `GET /admin/api/stats`, the `runtime_cache` object; an error when the answer has none
  - `func ClearSSDCache(ctx context.Context, a *engine.OpenAICompatAdapter) (int, error)` —
    `POST /admin/api/ssd-cache/clear`, returns `total_deleted`
- Produces, in `internal/web`: `type SSDRow struct{ Text, Confirm string; Unavailable bool }`,
  `func ssdRow(u omlx.CacheUsage, ok bool) SSDRow`, `ConfigView.SSD SSDRow`.

- [ ] **Step 1: Write the failing tests**

```go
func TestSSDRowText(t *testing.T) {
	// {22.6e9, 3, 200e9} → Text "22.6 GB of 200.0 GB · 3 files", Confirm "Delete 22.6 GB?"
	// {22.6e9, 1, 0} → "22.6 GB · 1 file"; {0,0,200e9} → "Empty"; ok=false → "Size unknown", Confirm "Really delete?"
	// Unavailable → Unavailable true
}
func TestSSDCacheRowInCacheSection(t *testing.T) // body: inside data-section="cache", `data-cact="clear-ssd-cache"`, `data-confirm="Delete 22.6 GB?"`, "SSD cache in use"
func TestSSDCacheRowUnavailable(t *testing.T)    // stats with ssd_cache_unavailable → "The SSD cache folder is not available."; no data-cact="clear-ssd-cache"
func TestSSDCacheRowUnknown(t *testing.T)        // no stats set (fake answers without runtime_cache) → "Size unknown", data-confirm="Really delete?"
func TestClearSSDCache(t *testing.T)             // POST /admin/engines/1/config/clear-ssd-cache → 200, message "Deleted 3 SSD cache files", usage non-empty; fake recorded "POST /admin/api/ssd-cache/clear"
func TestClearSSDCacheBusy(t *testing.T)         // clearStatus 409 detail "Splash model is busy" → 502, message contains "busy"
func TestSSDCacheScriptKeepsEdits(t *testing.T)  // engines.html: between "case 'clear-ssd-cache'" and the next "case '" there is "armed(", "/clear-ssd-cache", ".os-ssd-usage", and no "load("
```

`TestConfigNeedsCSRF` adds `/admin/engines/1/config/clear-ssd-cache`.

- [ ] **Step 2: Run them to verify they fail**

Run: `go test ./internal/web/ -run 'SSDRow|SSDCache|ClearSSDCache|ConfigNeedsCSRF' -count=1`
Expected: FAIL (undefined `ssdRow`, 404 on the route, missing markup).

- [ ] **Step 3: Implement**

- `configView` reads `omlx.SSDCacheUsage` and sets `v.SSD = ssdRow(u, err == nil)` (only when the
  settings read succeeded).
- The row, last in the Cache section (`{{if eq .ID "cache"}}`), per the spec's "Delete SSD cache":
  `<span class="os-ssd-usage">`, the button
  `class="btn btn-outline btn-danger btn-small" data-cact="clear-ssd-cache" data-confirm="{{$.SSD.Confirm}}"`
  (`$.SSD`: the row sits inside the sections range),
  or the unavailable line; `data-find` "ssd cache in use delete ssd cache cache"; not counted in
  "N settings".
- `handleConfigAction` case `clear-ssd-cache`: delete, then message
  `fmt.Sprintf("Deleted %d SSD cache %s", n, plural)` ("file"/"files"), then re-read the usage into
  `Usage` and log `omlx admin action … action clear-ssd-cache`; on error 502 with `omlxErrMessage`.
- Script: `post()` also returns `usage: data.usage`;
  `case 'clear-ssd-cache': if (!armed(btn)) return; r = await post('/clear-ssd-cache', {});` then on
  success `say(card, r.message)`, set `.os-ssd-usage` to `r.usage` and return before the generic
  `load()`; on failure `say(card, r.message, true)`.
- README: the Settings tab paragraph adds "and *Delete SSD cache* in the Cache section, which shows
  how much SSD cache is in use".

- [ ] **Step 4: Run the tests to verify they pass**

Run: the Step 2 command, then the four checks. Expected: PASS, clean, 18 ok.

- [ ] **Step 5: Commit**

```bash
git add internal/omlx/config_client.go internal/web/engines_config.go internal/web/engines_models.go internal/web/server.go internal/web/engines_config_test.go templates/engines.html README.md
git commit -m "feat(omlx): delete the SSD cache from the Cache section"
```

---

## After the tasks

A live look before the final review: a scratch gateway42 on another port (`PORT=4391`, scratch
`GW42_DB_PATH`) with a fake oMLX serving `fullSettings`, `/v1/models/status` and `/admin/api/stats`.
Open the Settings tab at 1440 px and 390 px: sections start closed, open and close, the find box
works, editing shows the bar and the pills, Discard resets, a reload keeps the open sections, and
Delete SSD cache arms, deletes, and keeps an unsaved edit in place.
