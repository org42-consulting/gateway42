# Retire omlx-manager (Phase 5) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Close omlx-manager's retirement: record the parity walk, fill the last gaps in gateway42's
Help and README, stop ai-in-a-box recommending omlx-manager, and mark omlx-manager's README retired.

**Architecture:** Documentation only, across three repositories, with one small Go test file that pins
the Help page to the code (alert defaults, in-page links). No product code changes: the walk below
found every routine feature already in gateway42.

**Tech Stack:** Go 1.27 tests over `html/template` (gateway42); Markdown (all three repos).

**Spec:** `docs/superpowers/specs/2026-12-17-omlx-manager-into-gateway42-design.md`, section
"Phase 5: retire omlx-manager" and its parity table.

## Global Constraints

- gateway42 pages stay in English; `ai-in-a-box/docs/tech-stack.md` is Dutch and stays Dutch.
- The Help page is for the customer's own admin, who never used omlx-manager: it does not name it. The
  README is for Org42 technicians and may.
- Plain words, and say what to do (anti-goal "engine jargon as the explanation").
- Archiving the omlx-manager GitHub repository is the user's own step. No push, merge or archive
  without the user.
- No real `brew`, `launchctl` or `plutil` in tests or checks; the `--watch` check reads plist files only.
- Checks for gateway42: `gofmt -l .` empty, `go vet ./...`, `golangci-lint run ./...` "0 issues.",
  `go test -race ./... -count=1` all ok; `TestTemplatesHaveNoInlineStyles` keeps passing.
- Work on a branch in each checkout: gateway42 `docs/retire-omlx-manager`, ai-in-a-box and
  omlx-manager `docs/omlx-manager-retired`. ai-in-a-box's untracked `.claude/` is not ours: leave it.

## Already settled while planning (2026-12-18)

- **`--watch` under launchd:** none on this Mac. `~/Library/LaunchAgents` holds only
  `com.gateway42.service`, `nl.org42.mfluxible` and `sh.brew.omlx`; no plist in `~/Library/LaunchAgents`,
  `/Library/LaunchAgents` or `/Library/LaunchDaemons` names `omlx-manager` or `--watch`. The box
  installer never installed omlx-manager (only `docs/tech-stack.md` mentions it). Other boxes cannot be
  checked from here: the omlx-manager README says how to find and remove a hand-made one (Task 4).
- **Gap found: a Hugging Face token for gated models.** omlx-manager could save a token and send it
  with a download (`hf_token`); gateway42 sends only `repo_id`, so oMLX falls back to the token stored
  on the box (`HF_TOKEN` or its login file). **Ruling (flagged for the user): dropped, not moved.**
  MLX models on Hugging Face are almost all ungated `mlx-community` copies, and moving it means a new
  secret in gateway42's database and a POST start for downloads (today a GET with the repo in the
  address). Help says what to do instead. Cost if wrong: a gated model needs Org42 to sign oMLX in on
  the box.
- **Difference found: sub-keys.** omlx-manager showed every sub-key's full value at any time and copied
  it; gateway42 shows a new key once, then only its last characters. Kept as gateway42 does it (a key
  that cannot be read back cannot leak from the page); recorded as a difference, not a gap.

## Review Focus

1. **Help names a default the code does not use** (for example 2 checks when `alert.Defaults()` says
   3): the admin trusts the page. Pinned by `TestHelpNamesTheAlertDefaults` (Task 2), which derives
   every expected string from `alert.Defaults()`.
2. **A Help link to a section that is not there** (`href="#help-…"` with no matching `id`): pinned by
   `TestHelpLinksResolve` (Task 2), with a mutation check.
3. **The retired README's removal steps unload the wrong service**: a technician copies them on a
   customer box where `com.gateway42.service`, `nl.org42.mfluxible` and `sh.brew.omlx` must keep
   running. The steps act only on a label the technician found by name, never a wildcard. Checked in
   Task 4 Step 2.
4. **tech-stack.md still recommends omlx-manager or `--watch` in a sentence nobody touched**: checked
   by the grep in Task 3 Step 2.
5. **The parity record claims a feature gateway42 lacks**: each row in Task 1 names the route or
   template that carries it, so the reviewer can spot-check any row.

---

### Task 1: Record the parity walk in the spec

**Files:**
- Modify: `docs/superpowers/specs/2026-12-17-omlx-manager-into-gateway42-design.md` (status line 3;
  Phase 5 section and parity table, lines 441–478)

**Interfaces:** none (docs).

- [ ] **Step 1: Create the branch and commit this plan**

```bash
cd /Users/org42/git/gateway42 && git checkout -b docs/retire-omlx-manager
git add docs/superpowers/plans/2026-12-18-retire-omlx-manager-phase5.md
git commit -m "plan: phase 5, retire omlx-manager"
```

- [ ] **Step 2: Re-check the evidence for each row**

Run: `grep -n -E 'HandleFunc' internal/web/server.go` and
`grep -n -E 'data-act=' templates/engines.html | grep -E 'pin|favorite|hide|unload|predelete'`
Expected: the routes and actions named in Step 3's table are all present.

- [ ] **Step 3: Add a "Checked 2026-12-18" column to the parity table**

One short entry per row naming where it lives. Use these:

| Row | Checked |
|---|---|
| Home | `/admin/panel` |
| Engines: add, remove, switch | `/admin/engines/add`, `/admin/engine-remove`, the engine list |
| Models: load … delete | `/admin/engines/{id}/models/action` (pin, favourite, hide and their undo, unload, delete), `models/settings`, `/admin/omlx-search` with the download stream; the saved Hugging Face token dropped (see below) |
| Will-it-fit, storage view | load preview; `models/storage` |
| Usage: leaderboard, delta, heatmap | `/admin/usage` |
| Usage: pricing, cost, budget, forecast | dropped |
| Usage: clear session counters | `config/clear-stats` |
| Splash screen | Splash card on the oMLX Overview |
| Service: both supervisors … | `internal/host/service.go` (`sh.brew.omlx`, `com.omlx.serve`), `service/{verb}` |
| Service: stop cost | Stop and Restart confirmations |
| Service: start from nothing | dropped |
| Sub-keys | `subkeys`, `subkeys/{fp}/rotate|delete`; a key is shown once (see below) |
| Activity | Overview |
| System | `/admin/system`; Overview *Checks* card |
| Alerts, notifications, `--watch` | `internal/monitor`, `internal/alert`; every omlx-manager rule has one (budget → token quota); notifications dropped |
| Why is it slow? | Overview (`internal/diagnose`) |
| Config | `config`, `config/snapshots…` (diff, restore, delete) |
| Logs | `/admin/logs`; Repeated problems |
| Error hints | `internal/web/hints.go` |
| Image engine | mfluxible kind: Overview, Models switch, Usage renders, Host & logs |
| Gateway screen, Chat, `--print` …, Themes … | dropped (as the table says) |

- [ ] **Step 4: Add "### What the walk settled" under Phase 5**

Three bullets, from "Already settled while planning" above: the `--watch` check and its result; the
Hugging Face token dropped, with the reason and its cost; sub-keys shown once. Change line 3 to
`Status: approved; all five phases built (archiving omlx-manager's repository is the user's step)`.

- [ ] **Step 5: Commit**

```bash
git add docs/superpowers/specs/2026-12-17-omlx-manager-into-gateway42-design.md
git commit -m "docs: the parity walk, every row moved or dropped"
```

### Task 2: Help and README cover what moved, and the alert defaults

**Files:**
- Modify: `templates/help.html` (Engines & Models section, lines 132–252; System and alerts table,
  lines 321–353)
- Modify: `README.md` (oMLX section, lines 193–256; Admin Dashboard intro, line 908)
- Test: `internal/web/help_page_test.go`

**Interfaces:**
- Consumes: `alert.Defaults() alert.Thresholds` (fields `MemWarnPct, MemCritPct, DiskWarnPct float64`,
  `DownAfter, StallAfter int`, `EngineCritAfterHours, QuotaWarnPct float64`); test helpers
  `withSessionStore`, `withTestDB`, `initTemplates`, `adminGet`, `testServer().handleAdminHelp`,
  `between(s, start, end string) string` (`engines_page_test.go:259`).

- [ ] **Step 1: Write the failing tests**

```go
// helpBody renders /admin/help.
func helpBody(t *testing.T) string // same setup as TestHelpPageShowsTheAddressInUse

func pct(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) + "%" }

// The Help page names each alert's default limit, as the code has it.
func TestHelpNamesTheAlertDefaults(t *testing.T) {
	d := alert.Defaults()
	sec := between(helpBody(t), `id="help-alerts"`, `<!-- Logs -->`)
	want := []string{
		fmt.Sprintf("%d checks in a row", d.DownAfter),
		fmt.Sprintf("%d checks", d.StallAfter),
		pct(d.MemWarnPct) + " used", "critical at " + pct(d.MemCritPct),
		pct(d.DiskWarnPct) + " full",
		pct(d.QuotaWarnPct) + " of its daily",
		"by default",
	}
	if d.EngineCritAfterHours == 0 { want = append(want, "never critical") }
	// each missing string is a t.Errorf naming it
}

// Every in-page link on the Help page lands on a section that exists.
func TestHelpLinksResolve(t *testing.T) {
	body := helpBody(t)
	// every href="#x" (regexp `href="#([A-Za-z0-9_-]+)"`) has id="x" in body; t.Errorf per miss;
	// and at least one link was found, so the test cannot pass on an empty page
}
```

Refactor `TestHelpPageShowsTheAddressInUse` to use `helpBody` only if its request (https host) still
fits; otherwise leave it as it is.

- [ ] **Step 2: Run them**

Run: `go test ./internal/web -run 'TestHelp' -count=1`
Expected: `TestHelpNamesTheAlertDefaults` FAILS (the table names no defaults yet, so `3 checks`,
`95% full`, `by default` … are missing). `TestHelpLinksResolve` PASSES: it guards links that are right
today. Prove it can fail: rename `id="help-usage"` to `id="help-usagex"`, run, watch it fail naming
`help-usage`, then restore.

- [ ] **Step 3: Write the Help additions**

System and alerts table, "What it means" column: name the default limit in each row that has one,
in the strings the test expects (for example "fails 2 checks in a row", "for 3 checks",
"90% used, critical at 95%", "95% full", "90% of its daily tokens"), and for other engines than oMLX
"never critical by default". Under the table, one sentence: these are the defaults, and the
Settings page's Alerts card shows and changes the values in use.

Engines & Models section, each a sentence or two in the existing style:
- **Splash:** the oMLX Overview has a Splash card when oMLX serves models through Splash: which model
  it serves with which draft, and how fast it generates.
- **Stop and Restart** ask first and say what they take away: the requests that fail, the models that
  leave memory and how long loading them again takes. Start never asks.
- **When oMLX refuses an action**, the message says why in oMLX's words, and where gateway42
  recognises the cause (out of memory, a prompt too long, an unknown model, oMLX not answering, a
  timeout) a line on what to do.
- **Gated models:** a model whose Hugging Face page asks you to accept its licence downloads only
  when oMLX on this Mac is signed in to Hugging Face with an account that accepted it; ask whoever
  installed the box. Most MLX models (the `mlx-community` ones) are not gated.

- [ ] **Step 4: Write the README additions**

- oMLX section, Models bullet, after the Hugging Face sentence: the gated-model sentence (technician
  wording: oMLX uses the token stored on the box, `HF_TOKEN` or its Hugging Face login; gateway42
  sends none).
- oMLX section, a new bullet after **Service**: **Error advice**, where an action oMLX refuses shows
  oMLX's message and, for a cause gateway42 recognises, a line on what to do (`internal/web/hints.go`).
- Admin Dashboard intro (line 908): one sentence that these pages replace omlx-manager, which is
  retired, and that the spec's parity table says where each of its features went.

- [ ] **Step 5: Run the tests and the checks**

Run: `go test ./internal/web -run 'TestHelp|TestTemplatesHaveNoInlineStyles' -count=1`
Expected: PASS.
Run: `gofmt -l . ; go vet ./... && golangci-lint run ./... && go test -race ./... -count=1`
Expected: no gofmt output, "0 issues.", every package ok.

- [ ] **Step 6: Commit**

```bash
git add templates/help.html README.md internal/web/help_page_test.go
git commit -m "docs: Help names the alert defaults and what moved from omlx-manager"
```

### Task 3: ai-in-a-box stops recommending omlx-manager

**Files:**
- Modify: `/Users/org42/git/ai-in-a-box/docs/tech-stack.md` (lines 12, 90, 92, 94, 96, 256, 288)

**Interfaces:** none (docs).

- [ ] **Step 1: Branch and edit, in Dutch**

```bash
cd /Users/org42/git/ai-in-a-box && git checkout -b docs/omlx-manager-retired
```

- Line 12 (advice table): the row becomes management by Gateway42, verdict *Vervangen*, advice that
  Gateway42 now manages the engines, models, service, alerts and logs, and omlx-manager is retired
  (December 2026).
- Lines 90–96 ("Beheer en gateway"): keep the 13 November reading as history, then say in a dated
  sentence (18 december 2026) that omlx-manager's features moved into Gateway42 and the tool is
  retired. Line 94 counts two management places (oMLX's own `/admin` and Gateway42), not three.
  Line 96 no longer recommends omlx-manager or `--watch`: monitoring is Gateway42's **System**-pagina
  and its alerts, which run all the time, also with nobody looking.
- Line 256: drop omlx-manager from the Org42 components to maintain.
- Line 288: fix the link (`oxml-manager` → `omlx-manager`) and add *(uitgefaseerd)*.

- [ ] **Step 2: Check no recommendation is left**

Run: `grep -n -i -E 'omlx-manager|--watch' docs/tech-stack.md`
Expected: every remaining line describes omlx-manager as retired or as the 13 November reading;
none advises using it or `--watch`. `grep -c oxml docs/tech-stack.md` prints `0`.

- [ ] **Step 3: Commit**

```bash
git add docs/tech-stack.md
git commit -m "tech-stack: omlx-manager is uitgefaseerd; beheer en alerts zitten in Gateway42"
```

### Task 4: omlx-manager's README says it is retired

**Files:**
- Modify: `/Users/org42/git/omlx-manager/README.md` (top, before line 3)

**Interfaces:** none (docs).

- [ ] **Step 1: Branch and write the notice**

```bash
cd /Users/org42/git/omlx-manager && git checkout -b docs/omlx-manager-retired
```

Under the `# omlx-manager` title, a `## Retired` section, then a horizontal rule and the old README
unchanged below it, introduced as the last version's documentation, kept for reference:

- It is retired as of December 2026; use gateway42's admin console
  (https://github.com/org42-consulting/gateway42). No further changes are planned.
- A short table: each omlx-manager screen (Home, Engines, Models, Usage, Service, Activity, System,
  Config, Logs, the image engine) → the gateway42 page or tab that has it now (from Task 1's table).
- What did not move, one line each with why: pricing, cost and budget (a box has no per-token cost;
  token quotas limit use); chat, templates and profiles (Chat42); macOS notifications and `--watch`
  (gateway42's monitor runs all the time and keeps the history); the Gateway screen (gateway42 is the
  page); the headless flags (the Usage page has a CSV); themes, keys and the clipboard (terminal only);
  writing an oMLX agent from nothing (the box uses the Homebrew service); a saved Hugging Face token.
- **A Mac that still runs `--watch` under launchd:** find it with
  `grep -l 'omlx-manager' ~/Library/LaunchAgents/*.plist`; for the file found, unload its label with
  `launchctl bootout gui/$(id -u)/<label>` (the label is the file name without `.plist`), then delete
  that file. Leave `com.gateway42.service`, `nl.org42.mfluxible` and `sh.brew.omlx` alone: they run
  the box.

- [ ] **Step 2: Check the removal steps cannot hit the box's services**

Run: `grep -n -E 'bootout|launchctl|\*\.plist' README.md | head -5`
Expected: the only new `bootout` is the one with `<label>`; no wildcard after `bootout`; the three
services are named as ones to leave alone.

- [ ] **Step 3: Commit**

```bash
git add README.md
git commit -m "README: omlx-manager is retired; gateway42 has its work"
```

## Finish

The final review reads all three branches (gateway42 by `review-package`; the other two by
`git diff main...docs/omlx-manager-retired` in each). The finishing menu covers all three branches;
nothing is merged or pushed before the user picks, and the GitHub archive stays the user's step.
