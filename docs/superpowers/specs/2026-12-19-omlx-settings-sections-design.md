# oMLX settings in sections, like oMLX's own page

**Status:** design approved 2026-12-19 (mockup D on the design canvas,
https://claude.ai/artifact/K5KgXsjA8srHFyQwp1JouF#artboard-Settings), plus a delete-SSD-cache action
asked for with the approval.

## Why

An oMLX engine's Settings tab has a card called **Server** that lists about 80 settings by their code
names (`max_concurrent_requests`) in 15 groups named after oMLX's JSON keys, sorted alphabetically,
almost all as plain text boxes; `integrations` alone has about 30 rows. The admin of the box is not a
developer. They asked for the card to look like oMLX's own Settings page
(`/admin/dashboard?tab=settings`), with sections that open and close, and for a way to delete the SSD
cache like the **Delete all SSD cache** button in "Runtime Cache Observability" on oMLX's dashboard.

## Goals

- The settings sit in oMLX's sections, in oMLX's order, each one opening and closing.
- Each row has a plain name, a one-line explanation, and the control on the right: a switch, button
  choices, a dropdown, a number with its unit, a text box or a password box.
- Settings that need a restart carry a **Restart** tag; risky ones carry a warning under the row.
- The Applications section picks each coding tool's model from the engine's own models.
- A find box searches names, explanations and code names, and opens the sections that match.
- While anything is unsaved, a bar sticks to the bottom of the screen with the count, Discard and Save.
- The Cache section shows how much SSD cache is in use and can delete it.

## Non-goals

- **No new settings.** The ones gateway42 cannot save yet (TLS, `logging.save_to_disk`,
  `scheduler.concurrent_priority`, `server.gpu_keep_warm_idle_window`, `model.single_model_mode`,
  `integrations.macos_say_enabled`, the Splash activation, sparse-KV, concurrency and finish-thinking
  settings, and the Transformers switches) stay out. Adding them is a separate change.
- Snapshots, restore, sub-keys, Maintenance, Connection and Remove keep working as they do. Restore
  still never writes null.
- No hot-cache delete (oMLX has one; nobody asked).
- The mfluxible and OpenAI-compatible Settings tabs do not change.

## Anti-goals

- A setting oMLX has and this design does not name must not vanish: it shows at the end of Advanced
  under a tidied name.
- Saving one setting must never change another. A current value that is not among a dropdown's
  options stays selectable and selected.
- Unsaved edits survive opening and closing sections, the find box, and deleting the SSD cache.
- No browser confirm dialogs: deleting uses the tab's in-place arming (the first click arms the
  button, a second click within 4 seconds confirms).

## Approaches

1. **oMLX's sections (chosen by the user).** gateway42 keeps its own table of sections, names,
   explanations and controls, and lays the settings out by it.
2. **The current 15 groups, restyled, with tidied names.** Less work, but `integrations` stays one
   30-row block. The user chose 1.
3. **Show oMLX's own page.** Ruled out: oMLX listens on 127.0.0.1 and is reached only through
   gateway42, and it would skip gateway42's snapshots.

## The design

### The card

- The card's title becomes **oMLX settings** (it was Server; one of its sections is now called
  Server). `id="set-server"` and `data-card="settings"` stay, so links and the script keep working.
- Under the title: "Stored in oMLX itself. Settings marked [Restart] take effect after oMLX restarts."
- A tools row: a find box ("Find a setting…"), **Open all** and **Close all**.
- Then one section per row of the table below, in that order. A section whose settings are all
  missing from the live answer (an older oMLX) is left out.
- Each section is a `<details>` element. Its `<summary>` holds the section's icon (the mockup's stroke
  icons), its title in small capitals (like oMLX and the Engines chip strip label), its description,
  and on the right: an "N changed" pill when it holds unsaved edits, a **Restart** tag when any of its
  settings needs one, "N settings", and a chevron.
- Every section starts closed. The browser remembers which sections are open, per engine
  (`localStorage`, key `gw42.omlx-open.<engine id>`), and opens them again after every reload of the
  card.
- The Settings tab's left menu lists Connection; then the label "oMLX settings" with one link per
  section, which opens that section and scrolls to it; then Sub-keys, Snapshots, Maintenance and
  Remove. The section links show only where the Server link shows today (a usable oMLX engine).

### A row

- The name, then a **Restart** tag when the setting only takes effect after a restart.
- The explanation under it, in the hint style. A warning (risky settings) under that, in amber.
- A small dot before the name while the row holds an unsaved edit.
- The code name is not shown. The find box matches it.
- Controls:
  - **Switch** for every true/false setting: a checkbox with `role="switch"`, styled as a switch.
  - **Choices** (2 to 4 buttons) for the sets marked *choice* below: a `<fieldset>` of radio buttons
    labelled by the row's name. A current value outside the set is added as an extra button showing
    the value itself, checked.
  - **Dropdown** for the sets marked *select*. A current value outside the list is added as an extra
    option showing the value itself.
  - **Model** dropdowns list "Not set" and every model on the engine (oMLX's `/v1/models/status`). A
    current value that is not on the engine stays as an option, "<id> (not on this server)". When the
    model list cannot be read, the row is a text box.
  - **Number**: a right-aligned text box (`inputmode="decimal"`) with its unit after it, and a
    placeholder where empty means something ("None", "Auto").
  - **Text** for strings and lists (lists separated by commas), **password** for secrets, as today.
- Restart: `server.host`, `server.port`, `mcp.config_path` as today, and also
  `memory.prefill_memory_guard`, `cache.hot_cache_only` and `cache.ane_compile_cache` (oMLX marks
  these too).
- Warnings keep coming from `omlx.Risky`, reworded:
  - host and port: "A wrong address or port locks out gateway42 and every client until it is fixed."
  - model folders: "Models are found here: a wrong folder makes them all disappear."
  - SSD cache folder: "In a new folder the cache starts again from empty."
- The save message names settings by their names ("Saved 2 settings · Port takes effect after a
  restart").

### Clearing a value

oMLX clears some settings when it is sent null (its request model reads `model_fields_set`). For these
paths only, choosing "Not set" or "Never", or emptying the box, sends null:

- `claude_code.opus_model`, `claude_code.sonnet_model`, `claude_code.haiku_model`
- `integrations.codex_model`, `opencode_model`, `openclaw_model`, `hermes_model`, `pi_model`,
  `vibe_model`, `copilot_model`, `dsh_model`
- `idle_timeout.idle_timeout_seconds`, `sampling.max_context_window_policy`
- `integrations.splash_path`, `integrations.splash_max_memory_gb`, `integrations.splash_ssd_cache_gb`

Every other empty value is refused as today.

### Closed sets checked by gateway42

These are refused server-side when the value is not in the set (`omlx.Enum`), with oMLX 0.8.6's own
lists: `server.log_level` trace, debug, info, warning, error, critical (adds trace);
`memory.memory_guard_tier` safe, balanced, aggressive, custom; `server.sse_keepalive_mode` chunk,
comment, off; `server.burst_decode_mode` off, light, balanced, aggressive;
`scheduler.prefill_priority` context, speed; `claude_code.mode` cloud, local;
`integrations.splash_kv_format` int8, bf16, nvfp4. The other dropdowns (host, search provider, result
content, idle timeout) offer common values but accept others, as oMLX does.

### The sections and rows

Rows in this order. *choice* and *select* list value = label. Unit and placeholder in brackets.
"Clearable" is the list above.

**Server** · "Address, port and log"

| Name | Path | Control | Explanation |
|---|---|---|---|
| Listen on | server.host | select: 127.0.0.1 = This Mac only (127.0.0.1), 0.0.0.0 = Local network (0.0.0.0) | Who can reach oMLX directly, without gateway42. |
| Port | server.port | number | The engine's connection above must use the same port. |
| Log level | server.log_level | select: trace, debug, info, warning, error, critical | How much oMLX writes to its log. |
| Largest audio upload | server.max_audio_upload_size | text | The biggest file a transcription request may send, such as 100MB. |

**Model** · "Where models are found and how they are listed"

| Name | Path | Control | Explanation |
|---|---|---|---|
| Model folders | model.model_dirs | text | Folders oMLX looks in, separated by commas. Empty: ~/.omlx/models. |
| Fall back to the default model | model.model_fallback | switch | Answer with the default model when a request names one that is not here. |
| Hide helper models | model.hide_helper_models | switch | Leave draft and assistant models out of the list clients see. |
| Use the Hugging Face cache | huggingface.hf_cache_enabled | switch | Also find MLX models in the standard Hugging Face download folder. |
| Hugging Face address | huggingface.endpoint | text | Where downloads from Hugging Face come from. Change it only for a mirror. |
| ModelScope address | modelscope.endpoint | text | The same, for downloads from ModelScope. |

**Resource management** · "Memory guard, requests at once and idle models"

| Name | Path | Control | Explanation |
|---|---|---|---|
| Memory guard | memory.prefill_memory_guard | switch | Pause long prompts and unload the least-used models before memory runs out. |
| Memory guard level | memory.memory_guard_tier | choice: safe = Safe, balanced = Balanced, aggressive = Aggressive, custom = Custom | How much memory stays free for other apps. |
| Custom ceiling | memory.memory_guard_custom_ceiling_gb | number [GB] [None] | Only used with the Custom level. |
| Requests at once | scheduler.max_concurrent_requests | number | More raises throughput but uses more memory. |
| Embedding batch size | scheduler.embedding_batch_size | number | Texts embedded in one pass. More is faster but uses more memory. |
| Chunked prefill | scheduler.chunked_prefill | switch | Let other replies continue while a long prompt is read. |
| Long prompts | scheduler.prefill_priority | choice: context = Max context, speed = Full speed | Max context accepts longer prompts at a slower prefill; Full speed keeps prefill fast and refuses prompts that would not fit. |
| Unload idle models after | idle_timeout.idle_timeout_seconds | select: (empty) = Never, 300 = 5 minutes, 900 = 15 minutes, 1800 = 30 minutes, 3600 = 1 hour, 14400 = 4 hours; another current value shows as "<n> seconds" | A model's own setting overrides this. |

**Cache** · "Prompt cache in memory and on the SSD"

| Name | Path | Control | Explanation |
|---|---|---|---|
| Prompt cache | cache.enabled | switch | Reuse the work on earlier prompts, so repeated context answers faster. |
| Memory cache size | cache.hot_cache_max_size | text | Prompt cache kept in memory, such as 8GB. 0 turns it off. |
| Memory only | cache.hot_cache_only | switch | Write nothing to the SSD; the cache is cleared on restart. |
| SSD cache folder | cache.ssd_cache_dir | text | (warning only) |
| SSD cache size | cache.ssd_cache_max_size | text | Such as 200GB. auto sizes it from the free space. |
| SSD cache in use | (action, below) | figure and **Delete SSD cache** | Deletes every model's SSD cache files. Prompts are read in full again until it fills up. |

**Generation defaults** · "Used when a request does not say"

| Name | Path | Control | Explanation |
|---|---|---|---|
| Context window cap | sampling.max_context_window_policy | number [tokens] [None] | Upper limit for models whose context length is known. Empty: no cap. |
| Fallback context window | sampling.max_context_window | number [tokens] | For models that do not say how much context they support. |
| Longest reply | sampling.max_tokens | number [tokens] | |
| Temperature | sampling.temperature | number | 0 is predictable; higher is more varied. |
| Top P | sampling.top_p | number | Nucleus sampling threshold. |
| Top K | sampling.top_k | number | 0 turns it off. |
| Repetition penalty | sampling.repetition_penalty | number | 1 turns it off. |

**Applications** · "Which model Claude Code, Codex and seven other tools use"

| Name | Path | Control | Explanation |
|---|---|---|---|
| Claude Code | claude_code.mode | choice: cloud = Claude subscription, local = This oMLX | Send Claude Code to this oMLX, or leave it on the Claude subscription. |
| Claude Code · Opus | claude_code.opus_model | model | |
| Claude Code · Sonnet | claude_code.sonnet_model | model | |
| Claude Code · Haiku | claude_code.haiku_model | model | |
| Claude Desktop names | claude_code.desktop_enabled | switch | Also answer to claude-opus, claude-sonnet and claude-haiku, for Claude Desktop. |
| Codex | integrations.codex_model | model | |
| OpenCode | integrations.opencode_model | model | |
| OpenClaw | integrations.openclaw_model | model | |
| OpenClaw tools | integrations.openclaw_tools_profile | text | The tool set OpenClaw gets, such as coding. |
| Hermes Agent | integrations.hermes_model | model | |
| Pi | integrations.pi_model | model | |
| Mistral Vibe | integrations.vibe_model | model | |
| Copilot CLI | integrations.copilot_model | model | |
| DeepSeek Harness | integrations.dsh_model | model | |

**MarkItDown** · "Turn PDF, Word and PowerPoint attachments into text"

| Name | Path | Control | Explanation |
|---|---|---|---|
| Convert attachments | integrations.markitdown_enabled | switch | Turn supported documents into text before the model reads them. |
| Show as a model | integrations.markitdown_expose_model | switch | List MarkItDown as a model, for direct conversion requests. |
| Largest file | integrations.markitdown_max_file_size_mb | number [MB] | Larger attachments are refused before conversion. |
| Files per request | integrations.markitdown_max_files_per_request | number | |
| PDF reader | integrations.markitdown_pdf_processing_engine | text | markitdown, or the name of an OCR engine. Scanned PDFs fail with markitdown, and tables may come out wrong. |

**Web search** · "The search tool chat models can call"

| Name | Path | Control | Explanation |
|---|---|---|---|
| Search provider | integrations.web_search_provider | select: ddgs = DDGS (all engines), ddgs_custom = DDGS (chosen engines), duckduckgo = DuckDuckGo, brave = Brave, searxng = SearXNG | DDGS needs no key. |
| DDGS engines | integrations.web_search_ddgs_backends | text | Only for DDGS (chosen engines): names separated by commas. |
| Brave API key | integrations.web_search_brave_api_key | password | Only for Brave. |
| SearXNG address | integrations.web_search_searxng_url | text | Only for SearXNG. |
| Results per search | integrations.web_search_max_results | number | 1 to 10. |
| Result content | integrations.web_search_content_mode | choice: snippet = Snippets, full = Full pages | Snippets keep the prompt small; full pages fetch each result. |
| Shorten pages | integrations.web_search_content_truncate | switch | Cut full pages to the length below. |
| Longest page | integrations.web_search_content_max_chars | number [characters] | |

**Splash** · "The second inference engine some models run on"

| Name | Path | Control | Explanation |
|---|---|---|---|
| Splash program | integrations.splash_path | text [Found automatically] | Empty: found automatically. |
| KV cache precision | integrations.splash_kv_format | choice: int8, bf16, nvfp4 | int8 holds about twice the context of bf16 in the same memory. |
| Memory limit | integrations.splash_max_memory_gb | number [GB] [Auto] | Empty: enough for the model's full context. |
| SSD cache | integrations.splash_ssd_cache_gb | number [GB] [Auto] | For each Splash model. Empty uses the oMLX SSD cache size; 0 turns it off. |
| Neural Engine prefill | integrations.splash_ane_prefill | switch | Read part of long prompts on the Neural Engine when that is faster. |

**MCP** · "Tools from MCP servers"

| Name | Path | Control | Explanation |
|---|---|---|---|
| MCP config file | mcp.config_path | text [Path to the MCP config] | |
| Offer MCP tools to clients | mcp.expose_tools | switch | Add oMLX's MCP tools to chat requests. Turn it off when a client brings its own. |

**Usage history** · "oMLX's own hourly token counts"

| Name | Path | Control | Explanation |
|---|---|---|---|
| Record usage history | usage.usage_history | switch | Turning it off keeps the history so far. |

**Network** · "A proxy for downloads and web search"

| Name | Path | Control | Explanation |
|---|---|---|---|
| HTTP proxy | network.http_proxy | text [http://proxy.example:8080] | |
| HTTPS proxy | network.https_proxy | text [http://proxy.example:8080] | |
| No proxy for | network.no_proxy | text | Host names separated by commas. |
| CA bundle | network.ca_bundle | text | A PEM file, for a network that inspects TLS. |

**Advanced** · "Tuning most boxes never need"

| Name | Path | Control | Explanation |
|---|---|---|---|
| Other names | server.server_aliases | text | Host names oMLX also answers to, separated by commas. |
| Stream keep-alive | server.sse_keepalive_mode | choice: chunk = Chunk, comment = Comment, off = Off | |
| Burst decode | server.burst_decode_mode | choice: off = Off, light = Light, balanced = Balanced, aggressive = Aggressive | |
| Keep the GPU warm every | server.gpu_keep_warm_interval | number [s] | Keeps the GPU out of its idle state between requests. 0 turns it off. |
| Keep mid-prompt system cache | server.preserve_mid_system_cache | switch | |
| Distributed inference | server.distributed_inference_enabled | switch | |
| Start on launch | server.auto_start_on_launch | switch | |
| Decode fairness | scheduler.decode_fairness | switch | |
| Model folder (old setting) | model.model_dir | text | Replaced by Model folders; kept for older setups. |
| Copy the memory cache to the SSD | cache.hot_cache_write_through | switch | Keep recent blocks in memory and also write them to the SSD straight away. |
| Neural Engine compile cache | cache.ane_compile_cache | switch | Reuse compiled Neural Engine programs across restarts. |
| Initial cache blocks | cache.initial_cache_blocks | number | Grows as needed. |
| GDN snapshot storage | cache.gdn_snapshot_storage | from its value | |
| GDN SSD split | cache.gdn_ssd_split_enabled | from its value | |
| GDN pending SSD size | cache.gdn_ssd_pending_max_size | from its value | |
| GDN sidecar precision | cache.gdn_sidecar_precision | from its value | |
| (any other editable setting) | | from its value | |

"From its value" uses today's rule (`fieldKind`): a switch for true/false, a number, a text box. The
tidied name of an unlisted setting is its last path segment with underscores as spaces and the first
letter capitalised ("Some new setting").

Hidden: `ui.language` and `ui.dashboard_layout` (they only change oMLX's own pages).

### Delete SSD cache

- The Cache section's last row, **SSD cache in use**, shows the size and file count, such as
  "22.6 GB of 200.0 GB · 3 files" ("1 file" for one; just "22.6 GB · 3 files" when oMLX gives no
  maximum; "Empty" when there is nothing), formatted by `engine.FormatBytes` like the Models tab. gateway42 reads it from
  oMLX's `GET /admin/api/stats` (`runtime_cache.total_size_bytes`, `total_num_files`,
  `disk_max_bytes`, `ssd_cache_unavailable`).
- Beside it, **Delete SSD cache** (outline, danger colour), with in-place arming: the first click
  turns it into "Delete 22.6 GB?" ("Really delete?" when the size is unknown); a second click within
  4 seconds deletes.
- gateway42 sends `POST /admin/api/ssd-cache/clear` (route
  `POST /admin/engines/{id}/config/clear-ssd-cache`, CSRF-checked like the other actions). oMLX deletes
  every loaded model's SSD cache files and the files of unloaded models, and answers
  `{"status":"ok","total_deleted":N}`.
- On success the card's message line says "Deleted N SSD cache files", and the row's figure is
  replaced by a fresh reading. **The card is not reloaded**, so unsaved edits stay.
- On failure the message line shows oMLX's reason (409 when a Splash model is busy, 503 when files
  could not be deleted); nothing else changes.
- When oMLX reports the SSD cache folder as unavailable, the row says so and has no button. When the
  stats cannot be read, the figure is "Size unknown" and the button still works.
- Deleting is logged like the other oMLX admin actions (`omlx admin action`, action
  `clear-ssd-cache`).

### Unsaved changes

- The script compares every control with its loaded value, as today, extended to radio groups (the
  checked radio's value) and to model and preset dropdowns (`data-initial` is the selected option's
  value).
- While the count is above 0: the bar shows "N unsaved change(s) · gateway42 takes a snapshot first",
  **Discard** (reloads the card) and **Save** (today's save). The bar replaces today's Save button row.
- Section pills and row dots follow the count as the admin types.

### Find

- Typing hides rows whose name, explanation, code name and section title do not contain the text
  (case ignored), hides sections with no row left, and opens the rest without changing the remembered
  open state. Nothing left: "No setting matches “…”." Clearing the box shows everything and puts the
  remembered open state back.

## Left to the builder

- The exact CSS, taken from mockup D (`.os-*` rules) and kept on the existing tokens; it must work at
  400 px wide (rows stack: name over control).
- Where the table and the icons live in Go and the template, following the code around them.
- Explanations may be tightened while building, if oMLX's source says something more precise; the
  meaning must not change.
