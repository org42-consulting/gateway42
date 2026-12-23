# Gateway42. — An opinionated AI gateway

**Authenticated, audited, rate-limited API gateway for local and remote LLMs. On-prem. Privacy-first.**

Gateway42. sits between your users and your AI inference backends, exposing an **OpenAI-compatible API** while adding authentication, per-user rate limiting, and full request logging. Its first-class engine is [oMLX](https://github.com/jundot/omlx) on Apple silicon — inference, plus model management and backend MCP tools from the admin UI — and it also serves any **OpenAI-compatible endpoint**: vLLM, LM Studio, llama.cpp, or the real OpenAI API. Any client or library built for the OpenAI API works with Gateway42. without code changes — just swap the base URL and API key.

<img width="1555" height="906" alt="Image" src="https://github.com/user-attachments/assets/561ec893-affb-4198-9f48-34e86a617f55" />

## Contents

- [Architecture](#architecture) · [Request pipeline](#request-pipeline)
- [What Gateway42. adds](#what-gateway42-adds) · [Design philosophy](#design-philosophy)
- [Quick start](#quick-start-not-for-production) · [Install as a service](#installing-gateway42-as-a-service-launchd)
- [Multi-engine support](#multi-engine-support) · [Engine selection](#engine-selection)
- [API reference](#api-reference) · [Claude Code / Anthropic API](#claude-code--anthropic-messages-api) · [Parameters](#parameters) · [Streaming](#streaming) · [Error codes](#error-codes)
- [Rate limiting](#rate-limiting) · [Token quotas](#token-quotas) · [Concurrency and load shedding](#concurrency-and-load-shedding)
- [Observability](#observability) · [Security model](#security-model) · [Storage and data handling](#storage-and-data-handling)
- [Admin dashboard](#admin-dashboard) · [Daily check and alerts](#daily-check-and-alerts) · [Usage page](#usage-page) · [Audit logs](#audit-logs) · [Logs page](#logs-page)
- [Configuration](#configuration) · [Timeouts and limits](#timeouts-and-limits)
- [Development](#development) · [Known design constraints](#known-design-constraints)

## Architecture

```mermaid
flowchart LR
    subgraph Backends["Inference Backends"]
        OMLX["oMLX\n127.0.0.1:8000"]
        OPENAI["OpenAI-compatible\ne.g. vLLM, LM Studio"]
    end

    GATEWAY["Gateway42\nPort 4200\nAuth · Logs · Rate Limit"]

    subgraph LAN["LAN / Team / Automation"]
        USERS["Human Users"]
        SCRIPTS["Scripts (OpenAI API consumers)"]
        AGENTS["AI Agents"]
        CHAT["Chat clients"]
    end

    USERS & SCRIPTS & AGENTS & CHAT -->|HTTP| GATEWAY
    GATEWAY -->|OpenAI API + oMLX admin API| OMLX
    GATEWAY -->|OpenAI API| OPENAI
```

You can run Gateway42. on the same machine as oMLX, with oMLX listening only on `127.0.0.1:8000` and never exposed over the LAN. Or point it at a remote OpenAI-compatible endpoint. Either way, all external access goes through the gateway.

### Request pipeline

Every request passes through the same middleware chain, outermost first. The order is deliberate:

| # | Middleware | Responsibility |
| - | ---------- | -------------- |
| 1 | `metricsMiddleware` | Records count, latency, and the in-flight gauge. Outermost so that a panic recovered below it has already resolved into a status by the time it measures. |
| 2 | `recoveryMiddleware` | Converts a panic in any handler below it into a response instead of a dropped connection, picking the response format from the path and from whether the response was already committed. |
| 3 | `corsMiddleware` | Applies CORS headers so browser-based OpenAI clients work. |
| 4 | `apiAuthMiddleware` | Resolves the Bearer token to a user once, for `/v1/*`, and puts it in the request context. |
| 5 | `rateLimitMiddleware` | Draws one token from the caller's per-minute bucket for every `/v1/*` request, rejecting an empty bucket before any handler runs. It reads the user step 4 put in the context — there is no bucket to draw from until a user is resolved — and answers in the path's own error envelope. No `Retry-After`: the bucket refills gradually across the minute, so any fixed "wait until" would be a guess. |
| 6 | `csrfMiddleware` | Rejects state-changing admin requests without a valid token — before any handler mutates state. |
| 7 | `requestLoggingMiddleware` | Writes the HTTP request log. Runs innermost so it can read the user resolved in step 4. |

Auth before rate limiting, and both before CSRF and before logging: the limiter needs the user
step 4 resolved to know whose bucket to draw from, and the request log needs that same context to
name the user who made the call and record the status a rejection actually produced.

The first two are the pair that is easy to get backwards. Middleware defers unwind inside-out, so
the layer that *writes* the panic response has to sit inside the layer that *measures* it. With
recovery outermost — the intuitive arrangement — a panic unwound through `metricsMiddleware` before
recovery ever saw it, and recovered panics were simply absent from the request count and the latency
histogram. Recording in a `defer` alone does not fix that; it only changes the symptom, because
metrics would then observe before recovery had written anything. Metrics outermost and recovery
second is what makes the two agree.

The cost of that ordering is that a panic in `metricsMiddleware` itself is no longer caught by the
application. It falls through to `net/http`'s per-connection recovery, which drops that one
connection and logs it — the process survives. That layer is a dozen lines of Prometheus calls with
label counts fixed at compile time, so the exposure is deliberately kept small.

All three layers that need the status code — metrics, recovery, and the request log — share a single
`statusRecorder`, installed by whichever runs first. They previously wrapped the writer one each,
which stacked three recorders per request and left only the innermost seeing the handler's own
`WriteHeader`.


## What Gateway42. adds

| Capability              | A bare local engine | Gateway42 |
| ----------------------- | ------------------- | --------- |
| Per-user LAN API        | No                  | Yes       |
| Anthropic Messages API  | Varies              | Yes       |
| Multiple engine backends| No                  | Yes       |
| Model-aware routing     | No      | Yes       |
| API key auth            | No      | Yes       |
| Per-user isolation      | No      | Yes       |
| Rate limiting           | No      | Yes       |
| Token quotas            | No      | Yes       |
| Upstream load shedding  | No      | Yes       |
| AI interaction logging  | No      | Yes       |
| HTTP request logging    | No      | Yes       |
| Log retention policy    | No      | Yes       |
| CSV audit export        | No      | Yes       |
| Full-text log search    | No      | Yes       |
| Prometheus metrics      | No      | Yes       |
| Admin dashboard         | No      | Yes       |
| Monitoring and alerts   | No      | Yes       |


## Design philosophy

- All access is **authenticated** via API keys — no unauthenticated requests reach the engine
- All API traffic is **logged** at the HTTP level for auditability, with AI interaction logs per user
- Rate limits **protect system stability** and prevent any single user from monopolizing inference
- The admin UI exists for **governance only**, not inference
- Inference backends stay **behind the gateway** — whether local or remote, they are never directly reachable by end users


## Quick start (not for production)

**Prerequisites:**

- Go 1.25 or newer (see `go.mod`)
- At least one inference backend: [oMLX](https://github.com/jundot/omlx) running locally (`brew install omlx`), or an OpenAI-compatible endpoint

No C toolchain is needed. Gateway42. uses a pure-Go SQLite driver (`modernc.org/sqlite`), so it
builds and runs without cgo — which also means `go test -race` works out of the box.

```bash
# 1. Build and start
go build -o gateway42 .
./gateway42

# 2. Open the admin UI and configure your first engine
open http://localhost:4200
```

> Default admin password is `admin123`. Change it after first login via the admin UI — logging in
> with the default locks the rest of the dashboard to the change-password form until you do.

After logging in, go to **Engines & Models** and choose **Add engine** to add your first engine (oMLX or OpenAI-compatible) before making API calls.


## Installing Gateway42. as a service (launchd)

Install Gateway42. as a persistent background service that starts automatically at login:

```bash
./install.sh
```

The script will:
- Build the binary from the current source (needs Go)
- Install it to `/usr/local/bin/gateway42`
- Create data directories at `~/.gateway42/` and `~/Library/Logs/gateway42/`
- Register and start a LaunchAgent (`com.gateway42.service`)

To update, pull the new source and run `./install.sh` again. Your settings in the LaunchAgent plist are
kept.

**Service management** — use the included `gateway42-service.sh` script:

```bash
./gateway42-service.sh start
./gateway42-service.sh stop
./gateway42-service.sh restart
./gateway42-service.sh status
```

Or directly with launchctl:

```bash
# View status, pid and last exit code
launchctl print gui/$(id -u)/com.gateway42.service

# Restart
launchctl kickstart -k gui/$(id -u)/com.gateway42.service

# Follow logs
tail -f ~/Library/Logs/gateway42/gateway.log

# Uninstall (removes binary and plist, preserves data)
./install.sh uninstall
```

The service restarts automatically on crash. It stops cleanly on `stop`.

It is a LaunchAgent, so it starts when the user who installed it logs in, not when the Mac boots. If the
gateway does not come up, see [Troubleshooting](README_SERVICE.md#troubleshooting).


## Multi-engine support

Gateway42. manages multiple inference engines from the admin **Engines & Models** page. Three engine types are supported:

### oMLX

Point the gateway at a local (or LAN-accessible) oMLX server, e.g. `http://127.0.0.1:8000`, and give
it oMLX's **main** API key. Inference uses oMLX's OpenAI-compatible API, relayed without
translation. On top of that the gateway uses oMLX's own API for:

- **Models** on the Engines & Models page's **Models** tab (`/admin/engines/models`): every model the engine
  has, favourites first, with its size, context window and state. Load (with a preview first: the
  memory it needs and what is free, how long loading takes, and, when oMLX has to make room, which
  model it will probably unload; the load keeps running if you leave the page), unload, pin,
  favourite, hide, and delete its weights after a confirmation. **Disk space** lists the same models
  by the size of their folders, with the last time each was used and what deleting the unused ones
  would free. A model counts as unused only when oMLX's usage history covers the last 30 days without
  a gap of more than a week, and neither that history nor gateway42's own request log has a request
  for it. Loaded, pinned and favourite models, and models that serve as the draft of another one, are
  never suggested. Each model's
  **settings** open in place: the everyday ones (temperature, top P, top K, repetition penalty, max
  output tokens, context window, default model) as checked fields, every other key oMLX returns
  behind **Advanced**, with a filter; only changed values are sent, and *Reset to defaults* clears
  them. Below the list, search MLX models on Hugging Face and download them to that engine with live
  progress. gateway42 sends no Hugging Face token, so a gated model downloads only when oMLX on that
  Mac has one of its own (`HF_TOKEN` in its environment, or its Hugging Face login). oMLX's admin
  routes accept only the main key, so a sub-key leaves management unavailable.
- **Usage** on the **Usage** tab (`/admin/engines/usage`): oMLX's own statistics for today,
  yesterday, 7, 30 or 90 days, or this month — requests, tokens, cache hits and speed, a leaderboard
  by model with each model's share and the tokens gateway42 relayed for it in the same window, tokens
  by hour, and a daily history. oMLX counts everything it served, including requests that did not go
  through the gateway. Reads `/admin/api/usage`; needs usage statistics turned on in oMLX. What went
  through gateway42 is on the [Usage page](#usage-page), linked from the tab.
- **Live load and memory** on the engine's **Overview** tab (`/admin/engines`):
  server state and version, active and waiting requests, generation/prefill tok/s and cache hit
  rate (averages since the server started), model memory against the ceiling with oMLX's soft and
  hard pressure limits, each loaded model and what it is doing (reading a prompt, generating and how
  fast, or idle and for how long), the models oMLX serves through Splash, the Mac's chip, RAM and GPU
  cores, and a check of each oMLX route with its latency. **Why is it slow?** names the likely causes,
  worst first, each with its evidence and what to try: requests waiting, memory pressure, heat, a
  model slower than its own best hour of the day before, a busy CPU beside an idle GPU, a prompt cache
  that rarely helps. It refreshes every 5 seconds by default. Reads `/health`, `/api/status`,
  `/admin/api/activity`, `/v1/models/status`, `/admin/api/device-info` and
  `/admin/api/global-settings`, each answer cached for 2 seconds; a route or field an older oMLX lacks
  blanks only its own section. The same overview is available as JSON at
  `/admin/engines/{id}/overview.json` (admin session required).
- **oMLX settings** on the **Settings** tab (`/admin/engines/config`): the settings gateway42 knows
  how to save through oMLX's `/admin/api/global-settings`, in oMLX's own sections, each opening
  and closing (the browser remembers which are open), with plain names and explanations,
  switches, choices, dropdowns and numbers with their units. A find box searches names,
  explanations and code names. Applications picks each coding tool's model from the engine's
  models; emptying a model, the idle timeout, the context cap or a Splash setting unsets it.
  Settings that need a restart carry a *Restart* tag and risky ones (bind address, port, model and
  cache folders) a warning. A setting a newer oMLX adds shows only once gateway42 knows how to save
  it (until then, change it on oMLX's own admin page); one it can save but has no row for shows at
  the end of Advanced. Only changed values are sent, from the bar that shows while anything is
  unsaved. The Cache section shows how much SSD cache is in use, with
  *Delete SSD cache* (oMLX's `/admin/api/ssd-cache/clear`, asked in place; it keeps unsaved edits). oMLX's own API key is not editable here, since gateway42 depends on it. Before
  every save and restore gateway42 stores a **snapshot** of the settings in its own database
  (the newest 30 automatic ones are kept, named ones until deleted). Snapshots never hold a secret;
  a restore shows what it will change first and never moves the bind address or port. Also on this
  tab: **sub-keys** (a new key is shown once, then only its last characters; rotate creates the new
  key before deleting the old one), *Reload model list* and *Clear live stats*.
- **Updates**, in the same tab's Maintenance card, for an engine on this Mac that Homebrew installed
  (oMLX), and for Splash, which oMLX runs some models with, when Homebrew installed that too. Once a
  day gateway42 runs `brew update` and `brew outdated` and shows whether there is a newer version;
  *Check now* does it at once, and the switch turns the daily check off. It is on by default and
  needs internet: without it the card says that the check failed, nothing raises an alert, and the
  next attempt is a day later. `brew update` refreshes the package lists of the whole
  Mac but upgrades nothing. **Update** runs `brew upgrade` in the background, with the options the
  engine was installed with, while the old version keeps serving; it can take a while, since oMLX is
  built from source, and Homebrew may also upgrade packages that oMLX uses or that depend on it.
  Then the engine restarts, which cuts off running requests and unloads its models, and the card says
  whether it answers. If the build fails, the engine is not restarted and the card shows what
  Homebrew said. A stopped engine stays stopped. A formula that is pinned or disabled in Homebrew has
  no button, and the card says why. Splash has its own **Update**, which does not restart oMLX: models
  that Splash already serves keep the old version until they are next loaded.
- **Service** on the **Host & logs** tab (`/admin/engines/service`), only for an engine on this Mac:
  which supervisor runs oMLX (`brew services` or a `com.omlx.serve` launchd agent, detected), its
  pid, port, plist and log; **Start / Stop / Restart** in the engine's header, each waiting up to a
  minute for oMLX to answer or go quiet. Restart and Stop ask first and say what they take away: the
  requests that fail, the models that leave memory, how long loading them again takes, and whether
  oMLX comes back by itself. Below that the models folder and how full its volume is, and the last 20
  entries of `~/.omlx/logs/server.log` at info and up, with anything shaped like a key masked. The
  whole log, with levels, search and **Repeated problems** (each warning or error once, with how often
  it came, when, and what to do about the ones gateway42 knows), is on the [Logs page](#logs-page).
  gateway42 runs these as its own user, so it needs no extra rights.
- **Error advice**: when oMLX refuses an action from these pages, the page shows oMLX's message and,
  for a cause gateway42 recognises (out of memory, a prompt longer than the context window, an unknown
  model, oMLX unreachable, a timeout, a server error), one line on what to do (`internal/web/hints.go`).
  A failed search or download gets that line only when oMLX itself could not be reached: what oMLX
  answers there is about Hugging Face, not about oMLX.
- **Backend MCP tools** — see [Backend MCP tools](#backend-mcp-tools).
- **Exact token counts** for `/v1/messages/count_tokens`, and the context window of each model in
  `/v1/models` (`max_model_len`).
- **Image URLs**, which oMLX does not fetch itself, inlined by the gateway (see `GW42_FETCH_IMAGE_URLS`).

### mfluxible (images)

[mfluxible](https://github.com/wesbiggs/mfluxible) renders images on the Mac (FLUX.2 and friends).
Add it with its base URL, e.g. `http://127.0.0.1:8420/v1`, as type **mfluxible (images)**. Image
requests (`/v1/images/generations`) pass through unchanged, as for any OpenAI-compatible engine; the
type adds pages that read mfluxible's `/health` only (every other figure comes from gateway42's own
request log), so its log carries one status line per read:

- **Recognition.** An mfluxible on this Mac saved as OpenAI-compatible (as the AI-in-a-box installer
  did before this type existed) is switched to the mfluxible type once, when its `/health` answers in
  mfluxible's shape, with a note on the dashboard's timeline. An engine an admin sets back to
  OpenAI-compatible stays that way; a remote one is never switched.
- **Overview**: the model it runs, its quantization, default steps and what it takes besides a prompt
  (only what `/health` reports true), or that it is still loading; the vision worker; MLX memory in
  use, cache and peak, each "not available" when mfluxible does not report it; and today's renders
  through gateway42, with failures and the average time.
- **Usage**: *Renders through gateway42* over the last 30 days — totals, then a table per day and per
  client, and a link to all of this engine's traffic on the [Usage page](#usage-page).
- **Models**: every model mfluxible supports, the one it runs, and for each model saved on this Mac
  (`<model_dir>/<key>-q<bits>/`, complete when it holds
  `transformer/model.safetensors.index.json`) its size and **Switch**. A model that is not saved here
  reads *Not on this Mac*: downloading is Org42's job, so a switch never starts a download. Switch
  asks first: images are unavailable for a few minutes, the model's **name in the model list
  changes** (gateway42 has no aliases, so an app that asks for the old name gets "model not found"
  until it uses the new one), and whether it fits in memory by the monitor's last reading (*Switch
  anyway* when it may not). A switch backs `config.toml` up next to itself as
  `config.toml.bak-YYYYMMDD-HHMMSS` (gateway42 never deletes a backup), rewrites only its top-level
  `model` value, atomically, and restarts the launchd agent. When the new model does not report
  loaded within 10 minutes — or its process exits, or it starts with another model — gateway42 puts
  the old file back and restarts mfluxible again; the header reads *Putting … back* until the old model
  answers. No switch is offered when the agent's environment
  sets `MFLUXIBLE_MODEL` (the environment beats the file), when no `config.toml` is read
  (`MFLUXIBLE_CONFIG=none`), when a LoRA is baked into the saved models, or when the model line cannot
  be read. `MFLUXIBLE_CONFIG`, `XDG_CONFIG_HOME`, `MFLUXIBLE_MODEL_DIR`, `XDG_CACHE_HOME` and
  `MFLUXIBLE_QUANTIZE` in the agent's environment are followed.
- **Host & logs**: the `nl.org42.mfluxible` launchd agent (or an older `com.mfluxible.serve`; two
  loaded at once are flagged), its pid and its plist, and
  `~/Library/Logs/mfluxible.log` with the status checks from this Mac left out and counted. Start,
  Stop and Restart work as for oMLX and say what they take away: the render that is running, and the
  model's memory. A first start downloads and prepares the model, which can take half an hour: after
  a minute the action answers at once, and the header and the dashboard read *Starting since 10:02*
  until it answers, its process exits, or 30 minutes pass. While it starts, the dashboard raises
  *mfluxible is starting* instead of *not answering*.

An image engine that stops answering is a warning, never critical at once: chat keeps working.

### OpenAI-compatible

Any other endpoint that speaks the OpenAI API format — vLLM, LM Studio, llama.cpp, or the real
OpenAI API. Provide the base URL and an API key if the endpoint requires one. Requests pass through
directly without translation.

### Migrating from Ollama

Earlier versions had a third engine type, Ollama, with its own adapter and translation to Ollama's
native API. It was replaced by oMLX. An engine saved as Ollama is migrated at startup to an
OpenAI-compatible engine on Ollama's own OpenAI-compatible endpoint (`<host>:<port>/v1`), with a
warning in the log, so it keeps serving chat completions, embeddings and models. What goes away is
what only the native API had: ollama.com search, pull and delete in the admin UI, and `num_ctx`.

The base URL works with or without its `/v1` — `http://127.0.0.1:8000/v1` (how oMLX, LM Studio and the OpenAI SDKs write it) and `http://127.0.0.1:8000` reach the same endpoints. A path prefix in front of `/v1`, such as a proxy mount at `/openai/v1`, is kept.

### Engine selection

When a request arrives at `/v1/chat/completions`, Gateway42. routes it to an engine that actually holds the requested model. The routing table is built from the same health probes that feed the dashboard, so adding a model to an engine makes it routable without configuring anything — and without a restart. When several engines report the same model, the table stores them in insertion order — the engine added first is the primary, the rest are its failover targets — and the handler walks the list, taking a concurrency slot from the first engine that has one. If the primary is down or at its concurrency cap, the request falls through to the next engine holding the model instead of failing.

A request for a model that no reachable engine reports gets `404` rather than being forwarded somewhere it will fail, and a request gets `503` only when every engine holding the model is at its concurrency cap. The Anthropic routes (`/v1/messages`) fail over the same way; a request to them without a `model` is rejected with `400` rather than guessed at. A request to `/v1/chat/completions` without a `model` goes to the first oMLX engine, or the first engine of any type when there is none.

You can add, edit, and remove engines on the Engines & Models page — no restart required.


## API reference

Gateway42. exposes an **OpenAI-compatible API** and an **Anthropic Messages API**, so both OpenAI
clients and Claude Code / the Anthropic SDKs can use it.
Point a client at Gateway42. by changing the base URL and providing a Gateway42 API key.

### Base URL

```
http://<your-host>:4200/v1
```

### Authentication

Pass the user's API key as a Bearer token:

```
Authorization: Bearer <api_key>
```

Requests with a missing, invalid, or deactivated key are rejected with `401 Unauthorized`.

### Endpoints

| Endpoint | Method | Description |
| -------- | ------ | ----------- |
| `/v1/chat/completions` | POST | Chat completion. Accepts OpenAI-format bodies. Set `"stream": true` for SSE streaming. |
| `/v1/embeddings` | POST | Embeddings. OpenAI-format body (`model`, `input`, `dimensions`, `encoding_format`, `user`), relayed to the engine as-is. |
| `/v1/messages` | POST | Anthropic Messages API, translated onto the same engines — see [Claude Code](#claude-code--anthropic-messages-api). |
| `/v1/messages/count_tokens` | POST | Input token count in Anthropic format: exact from engines that implement it (oMLX), otherwise estimated (≈ 4 bytes per token). |
| `/v1/responses`, `/v1/completions` | POST | Passed through to the engine's own implementation, streaming or not. Usage is read from the response for the request log and quota. |
| `/v1/audio/speech`, `/v1/audio/transcriptions`, `/v1/audio/translations`, `/v1/images/generations`, `/v1/moderations` | POST | Passed through as well (JSON or multipart; audio comes back as bytes). An engine without the endpoint answers `404`, which reaches the client. |
| `/v1/mcp/tools`, `/v1/mcp/servers` | GET | The backend MCP tools and servers of every engine that has them (oMLX), each tagged with its `engine`. See [Backend MCP tools](#backend-mcp-tools). |
| `/v1/mcp/execute` | POST | Runs a backend MCP tool (`{"tool_name", "arguments"}`) on the engine that exposes it. |
| `/v1/models` | GET | Returns the combined catalogue of every reachable engine. Each entry carries both OpenAI (`object`, `owned_by`) and Anthropic (`type`, `display_name`, `created_at`) fields. Duplicates are collapsed; an engine that is down is skipped rather than failing the listing. An oMLX model with an alias is listed under the alias only; requests may use the alias or the model's own ID. |
| `/v1/whoami` | GET | Reports the identity the caller authenticated as: `name`, `status`, `rate_limit_rpm`, and `key_created_at`. A no-side-effect way for a key holder to verify credentials without reaching the admin UI. It is a `/v1/` route, so it goes through the same rate limiting as the other `/v1` endpoints. |
| `/health` | GET | Returns `{"status": "ok"}`. No auth required. Use for uptime monitoring. |
| `/metrics` | GET | Prometheus exposition. Requires an admin session cookie, or `Authorization: Bearer <GW42_METRICS_TOKEN>` when that variable is set — see [Observability](#prometheus-metrics). |

`OPTIONS` on any `/v1/` path is answered as a CORS preflight. Any other path under `/v1/` returns
`404` — the surface is deliberately just these endpoints.

### Example — cURL

```bash
curl http://<host>:4200/v1/chat/completions \
  -H "Authorization: Bearer <api_key>" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "Qwen3-8B-4bit",
    "messages": [{"role": "user", "content": "Hello!"}]
  }'
```

### Example — Python (openai SDK)

```python
from openai import OpenAI

client = OpenAI(
    base_url="http://<host>:4200/v1",
    api_key="<api_key>",
)

response = client.chat.completions.create(
    model="Qwen3-8B-4bit",
    messages=[{"role": "user", "content": "Hello!"}],
)
print(response.choices[0].message.content)
```

### Claude Code / Anthropic Messages API

`POST /v1/messages` accepts Anthropic-format requests — system prompt, content blocks, images,
`tools`/`tool_choice`, `tool_use`/`tool_result` turns, streaming — and translates them onto the
OpenAI-shaped pipeline every engine already speaks. Rate limits, token quotas, concurrency slots,
metrics and the audit log are shared with `/v1/chat/completions`, and so is failover routing
(see [Engine selection](#engine-selection)). Errors on these paths use
Anthropic's envelope (`{"type":"error","error":{…}}`), with `not_found_error` for an unknown
model and `overloaded_error` when the engine is busy.

To run Claude Code through Gateway42.:

```bash
export ANTHROPIC_BASE_URL=http://<host>:4200
export ANTHROPIC_AUTH_TOKEN=<api_key>          # sent as Authorization: Bearer
# Claude Code asks for Claude model names by default; map every tier to a gateway model.
export ANTHROPIC_MODEL=<model-id-from-/v1/models>
export ANTHROPIC_DEFAULT_OPUS_MODEL=$ANTHROPIC_MODEL
export ANTHROPIC_DEFAULT_SONNET_MODEL=$ANTHROPIC_MODEL
export ANTHROPIC_DEFAULT_HAIKU_MODEL=$ANTHROPIC_MODEL
claude
```

Not translated: Anthropic server tools (`web_search`, `code_execution`, … — no local engine can run
them, so they are not offered to the model). Claude Code relies heavily on tool calling, so use a model
that supports it. It also assumes a 200k context window for model IDs it does not recognise; see
the Claude Code model-config docs to set the real window for your model.

Translated with care:

- **Images in tool results** (screenshots from computer use and browser tools) travel in a user
  message right after the tool messages, labelled with their tool call, because OpenAI tool messages
  carry text only.
- **Documents**: plain-text and content documents are inlined with their title and context. Inline
  (base64) PDFs, in a message or a tool result, are sent as an OpenAI `file` part, which oMLX turns into
  text with its MarkItDown integration (enabled by default) and the OpenAI API reads natively. A PDF
  given by URL or file ID becomes a one-line note.
- **Thinking**: when the request enables `thinking`, the engine's reasoning (`reasoning_content`,
  or `reasoning`) is returned as `thinking` blocks, streamed as
  `thinking_delta`, with an empty signature. Without it, reasoning is dropped as before.
  Thinking blocks sent back in history are not forwarded. The setting also reaches the engine:
  `chat_template_kwargs.enable_thinking` is `true` for `enabled`/`adaptive` and `false` otherwise,
  since Anthropic's default is no thinking.
  `output_config.effort` (the app's Effort control) becomes `reasoning_effort`, with `max` sent as
  `high`, and `thinking.budget_tokens` becomes `thinking_budget` (oMLX). `chat_template_kwargs` and
  `thinking_budget` are never sent to `api.openai.com`.
- **Sampling**: `top_k` is forwarded.
- **Streaming events**: a `ping` follows `message_start` and repeats every 10 s while the engine is
  silent, so clients and proxies keep a long prefill's connection open. `message_start` carries an
  estimate of `input_tokens`, which `message_delta` replaces with the engine's count.
- **Stop sequences**: `stop_reason` is `stop_sequence`, with `stop_sequence` set, when the engine
  reports which stop string it matched (vLLM's `stop_reason`). OpenAI's `finish_reason` alone cannot
  tell a stop sequence from a natural end, so engines that do not say report `end_turn`.
- **Thinking signatures** stay empty: they authenticate reasoning Anthropic's models produced, and
  there is nothing to sign for a local model's.
- **Parallel tool use**: `tool_choice.disable_parallel_tool_use` becomes `parallel_tool_calls: false`.
- **Failover**: `/v1/messages` tries every engine that holds the model, like `/v1/chat/completions`.

#### Backend MCP tools

An engine can bring its own MCP tools. oMLX, started with an MCP configuration, connects to the
MCP servers in it and adds their tools — named `server__tool` — to every chat, Responses and
Messages request, so the model can call them. It does not run them: the call comes back like any
tool call, and the caller is expected to run it through the engine's `POST /v1/mcp/execute`. A
client that only knows its own tools (Claude Desktop, Cowork, Claude Code, OpenAI SDK apps) cannot,
and the turn fails.

Gateway42. runs those calls itself, on `/v1/chat/completions` and `/v1/messages`, streaming or not:

1. A tool call for a backend MCP tool — one the engine lists under `/v1/mcp/tools` and the client
   did not offer itself — is executed through the engine's `/v1/mcp/execute`.
2. The call and its result are appended to the conversation and the engine is asked again, in the
   same response, until the model answers or calls one of the client's own tools, at most
   `GW42_MCP_MAX_ROUNDS` times.
3. The client gets one answer. Backend calls never reach it as tool calls. The text the model wrote
   before each call is part of the answer, usage is summed over all rounds, and a stream keeps one
   completion id, one finish and one message. Streams send pings or SSE comments while a tool runs.
   On `/v1/messages`, a client that sends the `anthropic-beta` flag `mcp-client-…` also gets each
   call and result as Anthropic's `mcp_tool_use` and `mcp_tool_result` blocks, and sending those
   back in history reproduces what the engine saw.

Details:

- **Name clashes:** the client's own tools always win, as they do in oMLX.
- **Mixed rounds:** a round that calls both kinds ends the loop with only the client's calls; the
  model can call the backend tool again on the next turn.
- **Tool failures:** a failing tool, or arguments that are not JSON, become an error result the
  model sees, not a failed request.
- **Logging:** every execution is logged with user, engine, tool and outcome.

The engine's MCP endpoints are relayed too, for clients that run the calls themselves — for example
on `/v1/responses`, which is passed through unchanged:

- `GET /v1/mcp/tools` and `GET /v1/mcp/servers`, combined across engines;
- `POST /v1/mcp/execute`, routed to the engine that has the tool.

MCP tools can have side effects (a filesystem or shell server). Through the gateway any valid API
key can trigger them, as any holder of the engine's own key could. `GW42_MCP=off` turns all of this
off. Anthropic's MCP connector, where the request names remote servers in `mcp_servers`, is a
different feature and is not supported: `mcp_servers` is dropped.

#### Prompt caching (Claude Desktop, Cowork, Claude Code)

Local engines (oMLX, vLLM, llama.cpp, LM Studio) have no `cache_control` markers; they reuse
the KV cache for the longest prompt prefix they have already seen. Gateway42 keeps that working:

- **Stable prefix.** The `x-anthropic-billing-header: …; cch=…;` line that Claude clients put at
  the top of the system prompt changes on every request. Forwarded, it would make every turn miss
  the cache at the very first token and reprocess the whole conversation. Gateway42 drops it. The
  rest of the translation is deterministic, so tools, system prompt and earlier turns reach the
  engine byte-identical from turn to turn. `cache_control` itself is accepted and not forwarded.
- **Cache usage reported.** An engine's `usage.prompt_tokens_details.cached_tokens` becomes
  `cache_read_input_tokens`, with `input_tokens` holding only the tokens the engine had to process,
  and every response carries the `cache_creation` object Claude Desktop reads. To check caching,
  look for `cache_read_input_tokens` well above zero after a session's first request. The request
  log and the quota still count the whole prompt.

To use Gateway42 with Claude Desktop / Cowork, set `inferenceProvider` to `gateway`,
`inferenceGatewayBaseUrl` to the gateway's URL, `inferenceGatewayApiKey` to a Gateway42 key (either
auth scheme works) and list the local model IDs in `inferenceModels`. Model auto-discovery only
shows Claude model IDs, so local models must be listed explicitly; set `behavesAs` on an entry to
choose the context window the app assumes.

The Clients page generates that configuration for you: the desktop-icon action on a client's row
downloads a JSON config for that client — `inferenceProvider: gateway`, the gateway's address,
the client's own API key, and an `inferenceModels` list mapping every engine model to a Claude
model (the tier oMLX labels a model with wins; failing that, a model with a ≥200K context window
maps to `claude-sonnet-5`, smaller ones to `claude-haiku-5`). The user loads it in Claude Desktop
with **Developer → Configure Third-Party Inference… → Import configuration…** (the same JSON the
configuration window exports).

### Parameters

Every engine speaks the OpenAI API, so the body is forwarded through an allow-list that
covers the standard fields plus the tool-calling and structured-output ones: `temperature`, `top_p`,
`seed`, `max_tokens`, `max_completion_tokens`, `frequency_penalty`, `presence_penalty`, `stop`, `n`,
`user`, `response_format`, `tools`, `tool_choice`, `parallel_tool_calls`, `logit_bias`, `logprobs`,
`top_logprobs`, `service_tier`, and `provider_options`. Parameters outside the list are dropped.
`stream` is always sent as an explicit boolean — `false` when the client omitted it — so the upstream
answers in the shape the gateway expects to read.
`stream_options` is added rather than forwarded: on a stream the gateway sets `include_usage` itself,
because an engine that was never asked for usage reports none and the request is then logged as free
rather than unmeasured. A client's own sub-fields are carried through; on a non-stream the field is
dropped. See [Streaming](#streaming) for what that means on the wire.
Whether an allowed parameter actually *works* depends on the upstream engine, not on Gateway42. —
LM Studio and vLLM support different subsets.

### Streaming

Set `"stream": true` to receive the completion as Server-Sent Events, in the OpenAI chunk format
the engine produces.

```
data: {"id":"chatcmpl-…","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":"Hel"},"finish_reason":null}]}

data: {"id":"chatcmpl-…","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"content":"lo"},"finish_reason":null}]}

data: {"id":"chatcmpl-…","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":2,"total_tokens":9}}

data: [DONE]
```

What that guarantees:

- **The first chunk declares `"role": "assistant"`**; later chunks omit it, so a client that
  accumulates deltas does not restart the message.
- **`finish_reason` is present and `null`** on every chunk until the last one. It is a key that
  exists rather than a key that is missing — some SDKs fault on absence. On the last chunk it is
  `"length"` if the reply was cut off by `max_tokens`, otherwise `"stop"`.
- **`usage` appears only on the final chunk.** A client that sums usage across chunks gets the right
  total instead of over-counting. The engine's stream is forwarded verbatim, so usage arrives in
  OpenAI's own extra chunk — the one whose `choices` array is empty.
  The gateway asks compat engines for that figure with `include_usage`, so it arrives even when the
  client did not request it. Index `choices` defensively rather than assuming every chunk has one.
- **The stream always ends `data: [DONE]`**, even if the upstream closes without sending its own
  terminator.
- **Buffering is disabled** (`X-Accel-Buffering: no`, `Cache-Control: no-cache`) and every chunk is
  flushed, so tokens arrive as produced even behind nginx.

If the upstream fails *after* the stream has started, the HTTP status is already committed and
cannot be changed. Gateway42. emits an error-shaped frame and then terminates normally:

```
data: {"error": {"message": "Stream interrupted", "type": "api_error", "code": null}}

data: [DONE]
```

Treat a frame carrying `error` as a truncated completion rather than as content. There is no server
`WriteTimeout`, deliberately — a long generation is not a stalled connection.

A stream is bounded by **silence rather than elapsed time**: it is cut after 60 s in which the engine
sent nothing, and at 30 minutes however steadily tokens arrived. A completion that keeps producing is
never cut for running long, which is the part that matters — at the ~58 tokens/s measured on the local
engine, two minutes is only about 6,900 output tokens, routinely exceeded by an agent prompt on a
reasoning model. Non-streaming completions keep a single total budget, `GW42_UPSTREAM_TIMEOUT`
(600 s by default), because a response that sends nothing until it is finished offers no other
progress signal; they are not subject to the 30 s response-header limit streams have, since such an
engine sends its headers only with the finished answer.

Hanging up mid-stream is handled: a client disconnect cancels the upstream call, which releases the
engine's concurrency slot immediately rather than waiting for the read to finish. A stream the gateway
had to cap is recorded in the request log with the reason in `upstream_error`, so a truncated answer
is distinguishable from a network failure without reading the process log.

### Error Codes

Errors use the OpenAI error envelope, so SDK error handling works unchanged:

```json
{"error": {"message": "Rate limit exceeded", "type": "rate_limit_error", "code": null}}
```

| Status | `type` | Meaning |
| ------ | ------ | ------- |
| `400` | `invalid_request_error` | Body is not valid JSON, or `messages` is missing |
| `401` | `authentication_error` | Missing, invalid, or deactivated API key |
| `404` | `invalid_request_error` | The requested model is not available on any reachable engine — including, on `/v1/chat/completions`, when no engine is reachable at all |
| `413` | `invalid_request_error` | Request body too large (over `GW42_MAX_REQUEST_BYTES`) |
| `429` | `rate_limit_error` | Per-minute rate limit exceeded, or daily token quota exhausted — wait before retrying |
| `502` | `api_error` | Gateway42. could not reach the engine, or the engine failed (5xx) or rejected the gateway's own engine credentials (401/403); also "no engines configured" on `/v1/models` and `/v1/messages` |
| `503` | `api_error` | Engine is at its concurrency cap — retry after the `Retry-After` interval |
| `500` | `api_error` | Internal server error, including a recovered panic. |

When the engine itself rejects a request, its verdict is passed on with the engine's own message instead of a 502: 400 and 422 become `400 invalid_request_error` (for example a prompt longer than the model's context window), and 404, 413 and 429 keep their status. On `/v1/messages` a context-window overflow is worded `prompt is too long: …`, the phrase Claude Code, Claude Desktop and Cowork match to compact the conversation and retry.
A panic inside a handler is recovered and reported rather than dropping the connection. How it is
reported depends on how far the response had already got:

- **Nothing written yet** — you get a normal `500` carrying the envelope above, so SDK error
  handling works the same as for any other failure.
- **Mid-stream** — the `200` and the SSE headers are already committed and the status cannot be
  changed, so the stream receives an error frame followed by `[DONE]`, identical in shape to an
  upstream stream failure. One client code path covers both.
- **Admin UI** — replies `text/plain`; the OpenAI envelope would be meaningless to the browser UI.

Two of these are worth distinguishing. A `404` is a **routing verdict** authored by Gateway42., not
a response relayed from an engine: it means the model appears on none of the engines the gateway
could reach. On `/v1/chat/completions` the verdict is about reachable engines, so with every engine
down — or none configured — the answer is a `404`: no reachable engine holds the model. A `502`
means the gateway picked an engine and it did not answer. The Anthropic routes, which still use the
single-engine path, keep the older rule: with every engine unreachable they fall back to the
default engine, so a total outage surfaces as `502` there rather than `404`.

Full error semantics, including how failures mid-stream are reported, are in
[OPENAI_COMPATIBILITY.md](OPENAI_COMPATIBILITY.md#errors).

### More help
Gateway42. has a built-in help page with additional information.
<img width="1342" height="865" alt="Image" src="https://github.com/user-attachments/assets/96734167-7790-40ae-baef-75d67c66b330" />


## Rate Limiting

Gateway42 enforces a per-user **token bucket**. A user configured for *N* requests per minute gets a
bucket of *N* tokens that refills continuously at *N* ÷ 60 tokens per second. Each request spends one
token; a request arriving at an empty bucket is rejected.

In practice: an idle user can burst up to *N* requests back to back, then sustains *N* per minute.
There is no window boundary to wait out — capacity returns gradually.

The limit is enforced in middleware rather than inside the completion handlers, so it covers every
`/v1/*` route — `/v1/models` and the Anthropic routes included, not just chat completions. A client
over its limit is turned away before it reaches a handler, whatever it is calling.

- Default: **10 requests per minute** per user
- Configurable per-user from the Admin Dashboard
- Returns `429 Too Many Requests` when exceeded
- Applies to scripts, automation, and pipelines
- Buckets are held in memory, so they also clear on restart. A user's bucket is dropped when they are
  deleted, and *Reset System* discards all of them at once
- Because buckets are per-process, running several instances behind a load balancer multiplies the
  effective limit by the instance count
- Default for new users is set by the `DEFAULT_RATE_LIMIT` environment variable
- A refused request never reaches the request log (the limit runs before it). Refusals are counted
  instead, per client per hour, held in memory and written every 5 seconds, and the
  [Usage page](#usage-page) shows them. A client hammering at its limit adds one row an hour, not one
  per refusal


## Token quotas

Rate limiting bounds speed; a quota bounds total consumption. A user with a daily token budget can
burst at their rate limit all day, but stops when the budget is spent, regardless of how slowly
they use it — which is what protects the operator from a user, or a buggy agent loop, burning
through all inference capacity over a long period. The two complement each other: the rate limit
protects the hardware from bursts, the quota protects the operator from sustained burn.

- Per-user, per-day: the budget resets at UTC midnight. The dashboard's quota panel says what time
  that is on the box, because every other day in the console (the Usage page, mfluxible's renders)
  starts at local midnight
- Input + output tokens combined, summed over the two completion paths — `/v1/chat/completions`
  and `/v1/messages` — so a client that only calls the Anthropic routes is gated too
- `0` means unlimited, the default for every user; quotas are opt-in
- Enforced on both completion paths before the body is read, so an over-quota client costs no
  parsing — the rejection is a `429` with `rate_limit_error`, "Daily token quota exceeded"
- **Fail-open on database errors**: a quota check that blocked all traffic on a DB hiccup would be
  worse than a slightly over-budget user
- The check reads the same `request_logs` table the [Token usage by client panel](#token-usage-by-client) aggregates —
  one indexed `SUM` on the read pool, no separate counter, and no new write on the request path


## Concurrency and load shedding

Rate limiting is per user and protects fairness. Concurrency limiting is per engine and protects the
hardware — a GPU serving twenty simultaneous generations is slower for everyone than one serving
eight and rejecting the rest.

Each engine has its own semaphore of `GW42_UPSTREAM_CONCURRENCY` slots (default 8). A request that
finds every slot taken waits up to **250 ms** for one, which is long enough to absorb a momentary
spike, then gives up:

```
HTTP/1.1 503 Service Unavailable
Retry-After: 2

{"error": {"message": "Engine busy, please retry", "type": "api_error", "code": null}}
```

This sheds load rather than queueing it. A queue would turn a capacity problem into a latency
problem, and clients would see timeouts with no explanation instead of an explicit signal they can
back off on. On `/v1/chat/completions` a request that finds its primary at the cap does not give up
there: it walks the failover list (see [Engine selection](#engine-selection)), waiting up to
250 ms at each engine holding the model, and answers `503` only when every one of them is busy.

The slot is held for the whole upstream call — including the full duration of a stream — and
released when the response completes, when the client disconnects, or when the stream's bound fires:
60 s of silence, or 30 minutes in total. Because a disconnect propagates cancellation upstream,
abandoned requests do not occupy slots until their timeout expires.

Rejections are counted in `gw42_upstream_busy_total`, labelled by engine, so a persistently busy
engine is visible rather than something users report anecdotally.


## Observability

### Health check

```
GET /health   →   {"status": "ok"}
```

No authentication. It reports that the gateway process is serving, not that any engine is
reachable — use it for process liveness and the dashboard for engine health.

### Prometheus metrics

```
GET /metrics
```

All series use the `gw42_` prefix:

| Metric | Type | Labels | What it tells you |
| ------ | ---- | ------ | ----------------- |
| `gw42_http_requests_total` | counter | `path`, `method`, `status` | Request volume and error rate |
| `gw42_http_request_duration_seconds` | histogram | `path`, `method` | End-to-end latency, 1 ms–30 min buckets. The upper end reaches the streaming ceiling so a long generation is measurable rather than landing in `+Inf` |
| `gw42_inflight_requests` | gauge | `path` | Requests in progress right now |
| `gw42_upstream_duration_seconds` | histogram | `engine`, `op` | Engine latency, 5 ms–120 s buckets. `op` is `chat`, `stream`, `embed`, `count_tokens`, `passthrough`, `list_models`, or `status`. For `stream` it is the time until the engine accepted the stream (response headers), not the whole generation |
| `gw42_upstream_errors_total` | counter | `engine`, `op` | Engine failures, separated from client errors |
| `gw42_upstream_busy_total` | counter | `engine` | Requests shed by the concurrency cap |
| `gw42_rate_limited_total` | counter | — | Requests rejected by the rate limiter |
| `gw42_logs_dropped_total` | counter | `kind` | Log entries dropped under write backpressure (`interaction` or `request`) |
| `gw42_panics_total` | counter | `path` | Handler panics recovered — see below for why this is separate |

Path labels are bucketed to keep cardinality bounded: `/v1/chat/completions`, `/v1/messages`, `/v1/models`,
`/health`, `/metrics` and the bare admin paths stay distinct, while `/admin/...` collapses to
`/admin/*` and numeric-tail routes like `/toggle/42` collapse to `/toggle/*`. Without this, one
series per user ID would accumulate forever.

`/metrics` accepts an admin session cookie or, for a scraper, the token in `GW42_METRICS_TOKEN`
sent as a Bearer token. It is a separate credential from user API keys, so it can be rotated
without touching any client. With the variable unset, only the admin session works.

```yaml
scrape_configs:
  - job_name: gateway42
    authorization:
      credentials: <GW42_METRICS_TOKEN>
    static_configs:
      - targets: ["gateway-host:4200"]
```

`gw42_logs_dropped_total` is the one to alert on: a non-zero value means audit entries were
discarded under load, so the logs are no longer a complete record.

`gw42_panics_total` exists because the status metric cannot carry the same fact. A panic before
anything is written appears there as a `500`, but a panic **mid-stream** appears as the `200` the
client actually received — that status was committed before the panic and cannot be rewritten, so
recording anything else would contradict the wire. In `gw42_http_requests_total` a truncated stream
is therefore indistinguishable from a healthy one; this counter is what makes it visible. Alert on
it directly rather than inferring panics from the `5xx` rate.

A recovered panic also produces a request-log row, carrying the same status the client saw: `500`
when nothing had been written, or the already-committed status when it had.

### Where token counts live

Token counts are deliberately **not** Prometheus series. They are per-client and per-model facts
whose value is historic rather than instantaneous, and exporting them as series would mean a label
combination per client-model pair accumulating forever — the same cardinality problem the path
bucketer above exists to avoid.

They live in the request log instead, one pair of integers per completion, and the dashboard's
[Token usage by client panel](#token-usage-by-client) aggregates them on demand. Query `request_logs` directly for
anything the panel does not show:

```sql
SELECT user_name, model_served, SUM(in_tokens + out_tokens) AS tokens
FROM request_logs
WHERE ts >= '2026-10-01T00:00:00Z'
  AND path IN ('/v1/chat/completions', '/v1/messages')
GROUP BY user_name, model_served
ORDER BY tokens DESC;
```

Streaming completions carry usage too: the gateway asks the engine for it with
`stream_options.include_usage`, so a streamed request is measured rather than logged as free.

### Application logs

Structured `slog` output goes to stderr, to `LOG_FILE`, and to an in-memory ring buffer that the
**Gateway** source of the [Logs page](#logs-page) renders, so recent application logs are readable
without shell access. They can be exported from there. The buffer keeps each record's message, not its
attributes: the full record is in `LOG_FILE`.


## Security model

| Concern | How it is handled |
| ------- | ----------------- |
| Admin password | PBKDF2-SHA256, 260,000 iterations, per-password random salt, stored in the Werkzeug `pbkdf2:sha256:…$salt$hash` format. Verified with a constant-time compare. |
| Admin login attempts | Five failed attempts **since the last successful login** open a lockout that doubles per subsequent breach (1 min up to 15 min), answered `429` with `Retry-After`. Counted rather than time-decayed: the guard's job is to bound the derive function's cost, which needs no clock. It is checked **before** the password is verified, so a brute-force run stops costing 260,000 derive rounds per guess — the CPU is the thing being protected, not just the guess rate. Deliberately global rather than per-client-address, because the address an attempt appears to come from is client-supplied (below); one correct password clears the guard entirely. |
| Default admin password | Logging in with the well-known default sets a must-change flag. While it is set, every dashboard page redirects to the Change Admin Password form — hosted on the Settings page — until the password is changed; login and logout stay reachable. The Settings page is deliberately unguarded because it hosts the form: guarding it would loop the redirect onto itself, and the flag clears only in the form's handler. |
| API keys | Generated from 20 bytes of `crypto/rand`, URL-safe base64 (~27 chars). Authenticated by their **SHA-256 hash** (`users.api_key`). Existing plaintext keys are rehashed automatically on startup. A second copy is kept **AES-256-GCM encrypted** (`users.api_key_enc`), only so the console can put a client's key in a generated OpenCode config; the secret is `GW42_KEY_ENCRYPTION_KEY`, or a random `api_key.secret` (mode 0600) created beside the database, so a copied database file alone yields no keys. |
| API key rotation | A new key is effective immediately: it replaces the user's stored key hash in one update, and the old key stops working at once (the user cache entry is dropped too, so it does not linger for the cache TTL). The new plaintext key is shown exactly once, as with every issued key. |
| Key display | Shown once, at creation or rotation, in the body of that response — never in a flash or cookie. Afterwards the key leaves the gateway only inside a downloaded OpenCode config (admin session, `Cache-Control: no-store`). Keys issued before encrypted storage existed cannot be recovered; issue a new one, which invalidates the old immediately (see API key rotation). |
| New users | Created **DISABLED**. A key cannot be used until an admin activates the account, so a key leaked in transit is not live by default. |
| Admin forms | CSRF token required on every state-changing POST; session cookie is `SameSite=Lax` and AES-encrypted as well as signed, so its contents (CSRF token, flash messages) are not readable client-side. |
| Engine credentials | Upstream API keys are stored in the database and never rendered back into the settings form. Editing an engine with the key field left blank keeps the stored key. |
| Input bounds | Request bodies capped at `GW42_MAX_REQUEST_BYTES`; each logged prompt and response truncated to `MAX_MESSAGE_LENGTH` and, only when `GW42_MAX_INPUT_LENGTH` is set, the text of each message sent to an engine truncated to it, both on a rune boundary so truncation cannot split a multi-byte character. |
| Log retention | Prompts and responses are deleted after `GW42_LOG_RETENTION_DAYS`, so stored user content has a bounded lifetime. |
| Panics | Recovered per request and returned as `500`; one bad request cannot take down the gateway. |

Three things to be aware of:

- **Traffic is not encrypted.** Gateway42. serves plain HTTP only, so API keys, the admin password,
  prompts and responses cross the network readable. Use it on a network you trust, or put a reverse
  proxy that terminates TLS in front of it and list that proxy in `TRUSTED_PROXIES`.
- **`X-Forwarded-For` is trusted for logging only.** When present it is logged in preference to the
  socket address: the first entry when `TRUSTED_PROXIES` is unset, or — with the variable set — the
  first entry, walking from the closest hop toward the client, that is not a trusted proxy. That is
  what lets a reverse-proxied deployment record the real client without trusting the whole chain.
  That header is client-supplied and therefore spoofable when Gateway42. is exposed directly. It is
  never used for authentication, authorization, or rate-limit identity — those key off the API key
  — and the admin login lockout is global for exactly this reason: an IP-keyed budget would be
  renewable at will by changing the header, and could be aimed at a real admin.
- **The `/v1` surface carries no CSRF protection and needs none.** It is token-authenticated and
  stateless, so there is no ambient browser credential to abuse. The admin UI is cookie-authenticated
  and is protected. Do not put a `/v1` route behind the session cookie, or the two models collide.

### HTTPS

HTTPS is on by default, and plain HTTP keeps working: both answer on the same port (`PORT`,
default 4200). The gateway tells them apart by the first byte a client sends, so
`https://box:4200` and `http://box:4200` are the same service. Set `GW42_TLS=off` to serve plain
HTTP only.

The certificate comes from one of three places, chosen in **Settings → HTTPS**:

- **The box certificate (default).** On first start the gateway creates its own certificate
  authority in `GW42_TLS_DIR` and issues a server certificate for `localhost`, its mDNS name and
  its private addresses. It renews that certificate automatically, also when the box's address
  changes. Devices trust the box once through the public page **`http://<box>:<port>/trust`**
  (QR code in Settings → HTTPS): a one-tap profile for iPhone, iPad and Mac, a certificate for
  Windows, Android and Linux, and instructions per platform. Nothing needs internet access. The
  CA is name-constrained to `.local`, `.lan`, `.internal`, `.home.arpa`, `localhost` and private
  address ranges, so even a stolen CA key cannot impersonate a public website.
- **An organisation certificate.** For customers with their own CA, whose root their managed
  devices already trust: the dashboard creates a signing request (the key stays on the box) and
  installs the signed certificate, or takes a certificate and key made elsewhere. No per-device
  steps.
- **`TLS_CERT` and `TLS_KEY`.** An operator-managed pair that overrides the dashboard. Replaced
  files are picked up within the hour.

Certificates are swapped without a restart. Chains may be in any order: the gateway serves the
certificate that matches the key first, followed by its intermediates. A certificate that cannot
be loaded is reported at startup instead of surfacing mid-serve; an organisation certificate that
stops loading falls back to the box certificate, with the reason shown in Settings.

**Plain HTTP on the network** can be switched off in Settings → HTTPS. Other devices are then
redirected to HTTPS (308, which keeps the method), except for the trust page; requests from the
gateway machine itself always pass. The admin session cookie is marked `Secure` only on HTTPS
requests, so logging in works on either scheme.

Claude Desktop 3P accepts a gateway URL over HTTPS, or plain HTTP only on a loopback address;
the HTTPS address (and a device that has trusted the box) is what the rest of the fleet uses.

See [HTTPS_SETUP.md](HTTPS_SETUP.md) for the details per device and for organisations.

## Storage and data handling

Gateway42. stores everything in a single SQLite database (`GW42_DB_PATH`, default
`./db/gateway.db`): users, engine configurations, the admin password hash, both log tables, and the monitor's readings
and alerts (see [Daily check and alerts](#daily-check-and-alerts)).

**Two connection pools, one file.** Writes go through a single connection
(`SetMaxOpenConns(1)`) because SQLite permits one writer at a time — serialising in the pool is
cheaper than contending for the file lock. Reads use a separate read-only pool of 8 connections. WAL
journalling is what lets those readers run concurrently with the writer instead of blocking on it.

**Log writes are asynchronous and batched.** Both log kinds go into a bounded queue (1,024 entries)
drained by a worker that commits a batch when it has 100 entries or 500 ms has passed, whichever
comes first. The batch is one transaction. If the queue is full the entry is **dropped** and
`gw42_logs_dropped_total` increments — under a burst, shedding a log line is preferable to
exhausting memory. On shutdown the writers are stopped and drained before the database closes, so a
clean exit does not lose buffered entries.

**Log search uses FTS5** with the trigram tokenizer, over contentless virtual tables kept in step by
`AFTER INSERT` / `AFTER DELETE` triggers. Trigram indexing is what makes substring and
partial-word search work rather than whole-word matching only. If the SQLite build lacks FTS5, the
flag is detected at startup and search falls back to `LIKE` — slower on large tables, same results.

**Retention pruning deletes in batches** of 500 rows, at most 200 batches per sweep. A single
`DELETE` spanning months of rows would hold the one writer connection for its entire duration and
block every log insert and admin write; batching interleaves the sweep with live traffic. Leftovers
carry to the next hourly run.

**The database file is kept compact under churn.** A maintenance sweep runs shortly after startup
and then daily. It always runs `PRAGMA optimize` — cheap, it only refreshes the query planner's
statistics — and runs `VACUUM` only when the freelist has grown past about 1,000 freed pages
(~4 MB): below that the freed pages will be reused by the next inserts anyway, and `VACUUM` is a
full file rewrite that is not worth it; above it, a file left bloated by churn is returned to the
OS. Separately, an FTS consistency check runs once at startup: the contentless indexes are kept in
step only by their triggers, and a trigger that failed mid-transaction — a disk full, a constraint
violation — leaves the index drifted, so search would return stale or missing results with no
error. The check counts each index against its source table, and when they disagree it repairs
the index in one transaction: a `delete-all` clear followed by the same backfill the schema
migration runs — the `rebuild` command SQLite normally offers is rejected on contentless tables,
so the repair takes the clear-and-refill path instead. A consistent index is left alone.

### Files on disk

| Path | Contents |
| ---- | -------- |
| `GW42_DB_PATH` (`./db/gateway.db`) | The database. Also `-wal` and `-shm` sidecar files while running. |
| `LOG_FILE` (`./logs/gateway.log`) | Application log. |
| `~/.gateway42/` | Data directory when installed as a service. |
| `~/Library/Logs/gateway42/` | Service logs when installed as a service. |

To back up, stop the gateway and copy the database together with its `-wal` and `-shm` files — or
use `sqlite3 gateway.db ".backup out.db"` while it runs. Copying the main file alone while the
gateway is live can capture a torn state, because recent commits may still be in the WAL. Avoid
placing the database on a network filesystem; SQLite locking over NFS/SMB is unreliable.


## Admin Dashboard

Access at `http://<host>:4200`. Admin-only — not intended for end users.

These pages replace omlx-manager, the terminal app that used to run the box and is now retired. The
parity table in `docs/superpowers/specs/2026-12-17-omlx-manager-into-gateway42-design.md` says where
each of its features went, and which were dropped.

### Default Admin Credentials

- No username
- Password: `admin123` (or the value of `ADMIN_PASSWORD` if set)
- **Change your password after first login** — logging in with the default locks the rest of the
  dashboard to the Change Admin Password form (on the Settings page) until you do

### User Management

Clients are managed on the **Clients** page in the sidebar. New users are registered with a unique API key and start in **DISABLED** status. Activate them manually once you have shared their key securely. Available actions per user:

| Action | Description |
| ------ | ----------- |
| Toggle status | Switch between **ACTIVE** and **DISABLED**. Only active users can make API requests. |
| Set rate limit | Adjust requests-per-minute (1–1000) per user. |
| Set token quota | Adjust the daily token budget (tokens per day, input + output combined, reset at UTC midnight) per user. Blank or `0` means unlimited — the default. |
| New API key | Generates a fresh key, effective immediately; the old key stops working at once. The new key is displayed once — copy it before leaving the page. |
| OpenCode config | Downloads an `opencode.json` that makes this gateway OpenCode's only provider: the gateway's address (as your browser reached it) with `/v1`, the client's API key, and every model the reachable engines serve, with context limits where the engine reports them. Keys issued before this feature are not stored; click *New API key* once first. |
| Export CSV | Downloads the AI interaction log (prompt, response, timestamp) for this user. Required before deletion. |
| Delete | Permanently removes the user and their log entries. CSV export must be done first. |

<img width="1555" height="906" alt="Image" src="https://github.com/user-attachments/assets/370260c3-4222-4f07-a983-c4e7bdf73713" />

### Token usage by client

Below the daily check, the dashboard shows what each client actually spent, broken
down by model, over a 24-hour, 7-day or 30-day window.

This reads the request log the gateway already writes — there is no second counter, no separate
pipeline, and nothing new on the request path. The aggregate runs once per dashboard load, on the
read-only connection pool, and the daily check's 30-second refresh does not rerun it, so the cost is
one indexed grouped query when an admin looks.

What the panel is careful to say:

- **`unreported` is not the same as free.** A completion whose engine returned no usage is
  indistinguishable in storage from one that genuinely cost nothing, so those requests are counted
  separately rather than folded into a zero. A client showing `27 unreported` means the numbers are
  missing, not that the traffic was cheap. Only answered requests (status below 400) count: a request
  that failed or was refused generated nothing, and the Usage page counts it as failed or refused.
- **A deleted client keeps its history.** Client names are copied onto each log row when it is
  written, so usage from last week does not disappear when the client is removed — those rows carry a
  `DELETED` badge instead of silently vanishing.
- **Counts only include completions.** `/v1/models` and `/v1/messages/count_tokens` are logged too,
  but they always carry zero tokens, so including them would make a client that merely polls the model
  list look like a heavy free user.
- **Token figures are abbreviated to three significant figures** (`1.28M`). The panel's job is
  proportion; *More on the Usage page* opens the same window on the [Usage page](#usage-page).

If the aggregate query fails, the card says so and the rest of the dashboard still renders — engine
health is the operational signal here, and it should not be lost to a failed report.

### Token Quotas

Below the usage panel, the dashboard shows each client's daily token budget: the limit, what has
been used of it, what remains, and a bar for the consumed fraction. Only clients with a positive
budget are listed — unlimited clients have no row, so a fleet with no budgets renders no panel at
all.

The budget is set from the **Token quota** column of the client table: type a number and click
*Set*; leaving the field blank or entering `0` clears it back to unlimited. The used figure is the
same request-log total the Token usage by client panel reads, summed over the current UTC day — one
aggregate, no second counter. The panel names the local time at which that UTC day starts.

### Usage page

*Traffic through gateway42* (`/admin/usage`, in the sidebar after Engines): what went through the
gateway, as opposed to oMLX's own per-model history on an engine's **Usage** tab. It reads only the
database, never an engine.

- **Periods**: today (since local midnight), the last 24 hours, the last 7 days and the last 30 days
  (local calendar days, today included). The request log is pruned after `GW42_LOG_RETENTION_DAYS`
  (default 30), so 30 days is the longest range. **Filters**: client, model and engine.
- **What counts as a request**: model work only — `/v1/chat/completions`, `/v1/messages`,
  `/v1/completions`, `/v1/responses`, `/v1/embeddings`, `/v1/images/generations`, the three
  `/v1/audio/*` routes and `/v1/moderations`. `/v1/models`, token counting and MCP calls are left out.
  **Renders** are image generations. **Unreported** is the dashboard's rule above.
- **The change** beside each total compares the same span one period earlier (today until now against
  yesterday until the same time). It is shown only when the log reaches back to the start of that
  earlier span: a fresh box, a reset log or the 30-day view show no change rather than a guess.
- **The heatmap** has a row per day and a column per hour. It measures tokens, or requests when the
  selection has none (an image engine). The shading is a log scale, so a quiet hour still shows beside
  a busy one; each cell's tooltip has the figure, and any unreported requests in that hour. Hours
  outside the period, and an hour a clock change skips, are blank.
- **Leaderboards** for clients, models and engines (the top 20, then *Other*). A client's *Refused*
  adds its quota refusals and its rate-limit refusals. A name with unreported requests says how many
  under it.
- **Speed**, per model, from completed chat requests: time to first token (median and 95th percentile,
  the latter from 20 requests up), output tokens per second (median) and duration.
- **How requests ended**: completed; cut short (the client left or the stream broke); failed (the
  engine failed, or a status of 500 and up); refused by the daily quota; rejected (any other status of
  400 and up); and refused by the rate limit. The last is counted per client per hour, so it is not
  part of *Requests* and is not known per model or engine.
- **Download CSV** gives one row per local day, client, model and engine: `day`, `client`, `model`,
  `engine`, `requests`, `renders`, `input_tokens`, `output_tokens`, `unreported`, `failed`,
  `refused_quota`, `refused_rate_limit`. Rate-limit refusals have their own rows (empty model and
  engine) when no model or engine filter is set. A cell that starts with `=`, `+`, `-`, `@`, a tab or a
  carriage return gets a leading `'`, so a spreadsheet never runs a model name as a formula.

### Engine Management (Engines & Models page)

The Engines & Models page shows every engine as a chip across the top of the engine card, with its status in a few
words, as on the Dashboard; everything below the chips is about the selected engine. You can:

- **Add** a new oMLX or OpenAI-compatible engine — name it, provide the base URL (with its port) and the API key
- **Edit** an engine's connection details or API key on its **Settings** tab — leave the key blank to keep the current one
- **Remove** an engine you no longer need, also on **Settings**
- **Test connection** — tries the values typed into the connection form without saving them
- **Test all** — probes every engine already added, with its saved values. A refusal is reported with the engine's status and reason (e.g. `401 Unauthorized: Invalid API key`), so a wrong key and a wrong URL are told apart
- **Manage oMLX models** — an oMLX engine has a **Models** tab, which lists, loads, unloads, configures and deletes models and downloads new ones from Hugging Face (see [oMLX](#omlx)). A download runs on the engine, so closing the page stops only the progress display; a downloaded model is routable as soon as it finishes

<img width="1554" height="806" alt="Image" src="https://github.com/user-attachments/assets/d99401c0-f270-4da4-837f-9a7568643520" />

### Daily check and alerts

While gateway42 runs, it reads every engine and the Mac it runs on every 15 seconds, whether or not
anyone has the console open. Those readings feed three places:

- **The dashboard** opens with one sentence: *Everything is running*, or the worst open alert and since
  when. It says so only when every engine answered the last check. Below it: the Mac's memory and today's tokens and requests (images made, once the box has made
  one), what needs attention with the one action that helps (also a model that is slower than usual, or
  a program that takes the CPU), what happened since your last visit (loads
  less than 30 minutes apart are one visit), and every engine. An oMLX engine on this Mac that is down gets a **Start** button. An open page refreshes
  every 30 seconds, and says so when gateway42 itself stops answering. The number beside *Dashboard* in the sidebar is the count of open alerts.
- **The System page** (`/admin/system`) shows processor, graphics, memory, disk and thermal state now,
  24-hour and 7-day charts of them and of each engine's active requests, model memory and generation
  speed, and every alert of the last 90 days, filtered by subject and severity.
- **The Alerts card on the Settings page** sets the limits below. A change counts from the next check.

| Alert | Fires when | Severity |
| ----- | ---------- | -------- |
| An engine is not answering | 2 checks in a row fail | Critical for oMLX. Other engines: a warning, critical after *Hours until critical* (0 = never, the default) |
| An engine is stopped | It was stopped from this console | Warning, until it answers again |
| An engine rejects its API key | It answers `401` or `403` | Warning |
| Model memory pressure | oMLX reports pressure on its model memory | Warning at its soft limit, critical at its hard limit |
| A queue is stuck | Requests wait and none finish for 3 checks | Warning |
| Two services run one engine | Homebrew and the launchd agent are both loaded | Warning |
| A port is held by another process | No service started the process on the engine's port | Warning |
| System memory | 90% used, 95% used | Warning, critical |
| Disk | 95% of the startup disk used | Warning |
| Thermal throttling | macOS reports it | Critical |
| Token quota | A client has used 90% of its daily quota, or all of it | Warning |

An alert stays one line in the history from when it starts until it clears, also when it gets worse in
between. A reading that hovers at its limit does not start a new one each time: memory and disk clear two
points below the limit, memory pressure and throttling after four good checks in a row. Alerts are shown in the console only; nothing is sent by email or to another system.

A reading that fails is shown as *not available* and breaks the line in a chart. It never raises an
alert and never clears one. When gateway42 itself was not running, or the Mac slept, the history says
so, and the alerts that were open end there: nobody was looking, so nobody knows when they cleared. When
the readings could not be saved for a while, the history says that too. A stop, start or restart from the
console is not an outage, unless the engine still does not answer when the wait for it is over.

Readings are kept for 7 days and alerts for 90. *Reset System* leaves both alone.

### Audit Logs

Gateway42. maintains two layers of logs:

**HTTP request log** — every API request to `/v1/` is recorded with: timestamp, client name, IP address, HTTP method, path, response status code, and the model asked for (also when the answer is a `404` because no engine has it). Color-coded status badges make it easy to spot errors at a glance. This is what the main **Logs** page shows.

**AI interaction log** — the prompt and response for each chat completion, stored per user. Accessible via the per-user **Export CSV** button on the Users page. For a streamed completion the response is what the client actually received — the content, plus each tool call as `[tool_call name] arguments` — and a stream that did not finish normally ends with `[stream interrupted]` or `[client disconnected]`.

Note that the request log covers `/v1/` only. Admin page views are not recorded there — they appear
in the application log instead.

The request log is one of the sources on the [Logs page](#logs-page).

**Both logs are written asynchronously.** Entries are queued and committed in batches, which keeps
logging off the request's critical path — but it also means a log write is not synchronous with the
request it describes. If the queue saturates under a sustained burst, entries are **dropped** rather
than buffered without limit, and `gw42_logs_dropped_total` records how many. If completeness of the
audit trail matters for your deployment, alert on that counter being non-zero.

Client IP comes from `X-Forwarded-For` when present — the first entry by default, or the first
untrusted entry walking from the right when `TRUSTED_PROXIES` is set — falling back to the socket
address. That header is client-supplied, so treat the IP as informational metadata — it is never
used for authentication or rate-limit identity.

Request logs:  
<img width="1554" height="535" alt="Image" src="https://github.com/user-attachments/assets/f25e6fc7-ca3c-42b2-b5ae-bc370a4652c5" />

**Retention** — both tables are pruned automatically. Rows older than `GW42_LOG_RETENTION_DAYS` (default 30) are deleted by a sweep that runs at startup and hourly thereafter. This matters most for the AI interaction log, which holds full prompts and responses: without it that table grows with traffic and keeps user content forever. Set the variable to `0` to disable pruning and keep everything.

### Logs page

One card for every log (`/admin/logs`), one log at a time. The sources are **Requests**, **Gateway**
(gateway42's own application log), then each engine whose log is on this Mac (oMLX's server log,
mfluxible's log), in the engine list's order. The source, the filter and the level stay in the
address, so a reload, or a link with `?q=req_…`, lands on the same view.

- **Search**: words are ANDed and `-word` excludes (`omlx -health`). Matching ignores case and is a
  substring, so `192.168` finds a subnet and `compl` finds `/v1/chat/completions`. Anything typed is
  literal text: quotes, `%`, `_` and FTS words such as `OR` or `NEAR` match only themselves. On the
  request log a request id (`req_` and 16 hex digits, as error messages quote it) finds that request;
  other words look in the client, path, IP, model and engine. Words of three characters or more use the
  FTS5 trigram index, shorter ones (and every word on a SQLite build without FTS5) a `LIKE`.
- **Levels** are floors, each with its count for the current search. Requests: *All*, *Problems*
  (status 400 and up, cut short, or failed), *Failed* (status 500 and up, or an engine error). The
  gateway and engine logs: *All*, *Info and up*, *Warnings and up*, *Errors*. The default is info.
- **Follow** reloads every 3 seconds, and turns itself off on a page past the first, where new rows
  would push the page along. The request and gateway logs show 25 rows a page.
- **Requests**: click a row for its details (request id, model asked for and served, engine, time to
  first token, tokens, outcome, engine error). *Export CSV* downloads the whole request log with every
  column; *Reset System* is below.
- **Gateway**: *Export CSV* downloads what the filter and level show; *Clear* empties the in-memory
  buffer (the last 500 entries).
- **An engine**: *Repeated problems* shows each warning or error once, with how often and when it came
  and what to do; *Download* is the whole current log. Status checks are left out and keys are masked.
  The engine's **Host & logs** tab keeps the last 20 entries at info and up, with Follow and Download,
  and links here.
- Every CSV the console writes (these two, the Usage CSV and a client's AI interaction log) starts a
  text cell that a spreadsheet would run as a formula with `'`: a model name, a User-Agent or a prompt
  is whatever the caller sent.

### Reset System

Permanently deletes all audit logs and rate-limit counters. User accounts and engine configurations are not affected. This action cannot be undone.

Retention pruning is the routine version of this: it trims by age on a schedule, where Reset System is all-or-nothing and manual.



## Configuration

All configuration is via environment variables. No variables are strictly required — sensible defaults are applied. Engine connections are managed through the admin UI, not environment variables.

| Variable | Default | Description |
| -------- | ------- | ----------- |
| `ADMIN_PASSWORD` | `admin123` | Password for the admin login page. **Change after first login.** |
| `PORT` | `4200` | Port the HTTP server listens on. Avoid `7000` on a Mac: AirPlay Receiver uses it (see [Troubleshooting](README_SERVICE.md#troubleshooting)). |
| `GW42_DB_PATH` | `./db/gateway.db` | Path to the SQLite database file. Avoid network-mounted filesystems. |
| `DEFAULT_RATE_LIMIT` | `10` | Default requests-per-minute for newly registered users. |
| `SESSION_TIMEOUT` | `3600` | Admin session lifetime in seconds. |
| `GW42_SESSION_KEY` | _(empty)_ | Base secret for signing and encrypting session cookies. Set it to keep sessions valid across restarts — unset, fresh random keys are generated at every boot and all users are logged out on restart. Derivation is `SHA-256(secret + "\|hash")` for the HMAC key and `SHA-256(secret + "\|block")` for the encryption key, so one secret safely yields two independent 32-byte keys. |
| `GW42_KEY_ENCRYPTION_KEY` | _(empty)_ | Secret that encrypts the stored copy of each API key (for the OpenCode config export). Unset, a random secret is created in `api_key.secret` beside the database on first start. Changing or losing it only stops existing keys from being exported; they keep authenticating. |
| `MAX_MESSAGE_LENGTH` | `262144` | Maximum bytes stored per prompt or response in the AI interaction log (~256 KB). It does not limit what reaches the model. |
| `GW42_MAX_INPUT_LENGTH` | `0` | Maximum bytes of text per message sent to an engine; longer text is truncated. `0` sends every message whole, so model input is bounded only by `GW42_MAX_REQUEST_BYTES`. |
| `GW42_UPSTREAM_TIMEOUT` | `600` | Seconds a single non-streaming engine call may take. Streams are bounded by silence instead (60 s without a byte), up to 30 minutes. |
| `GW42_MCP` | `on` | Backend MCP tools: executing their calls on the chat and messages routes, and the `/v1/mcp/*` endpoints. `off` turns both off; calls for backend tools then reach the client unrun. |
| `GW42_MCP_MAX_ROUNDS` | `8` | Most rounds of backend MCP calls one request may execute before the answer is returned as it stands. |
| `GW42_FETCH_IMAGE_URLS` | `true` | Download `http(s)` images for oMLX, which only takes images as `data:` URIs. Only public addresses are fetched (loopback, private, link-local and CGNAT ranges are refused, also after DNS and redirects), within 15 s and 20 MB, and only image content types. `false` sends URL images to oMLX as they are, and it rejects them. |
| `GW42_MAX_REQUEST_BYTES` | `33554432` | Maximum API request body (32 MiB, the Anthropic API's own limit). Claude Desktop, Cowork and Claude Code resend the whole session, screenshots included, on every turn, so this bounds the usable conversation, not a single message. Larger bodies get `413`. |
| `LOG_LEVEL` | `INFO` | Log verbosity: `DEBUG`, `INFO`, `WARN` (or `WARNING`), `ERROR`. An unrecognised value falls back to `INFO` with a warning. |
| `LOG_FILE` | `./logs/gateway.log` | Application log file, written in addition to stderr; the directory is created if needed. Set it empty to log to stderr only. When stderr is already redirected to this same file (as `install.sh` does under launchd) it is written once, not twice. |
| `GW42_TLS` | `on` | HTTPS and plain HTTP on the same port. `off` serves plain HTTP only. See [HTTPS](#https). |
| `GW42_TLS_DIR` | `tls` beside the database directory | Holds the box CA and the certificates managed in Settings → HTTPS (`~/.gateway42/tls` for an `install.sh` service). Keys are written `0600`. |
| `TLS_CERT` | _(empty)_ | Certificate (chain) file. With `TLS_KEY`, overrides the certificate chosen in the dashboard. |
| `TLS_KEY` | _(empty)_ | Private key file for `TLS_CERT`. |
| `GW42_UPSTREAM_CONCURRENCY` | `8` | Maximum simultaneous in-flight requests per engine. Requests beyond this are rejected with `503` and a `Retry-After` header rather than queued. |
| `GW42_METRICS_TOKEN` | _(empty)_ | Bearer token a Prometheus scraper can use for `/metrics`. Unset means only an admin session can read it. |
| `GW42_LOG_RETENTION_DAYS` | `30` | Age after which interaction and request-log rows are deleted. A sweep runs at startup and hourly thereafter. Set to `0` to keep everything — note that interaction logs hold full prompts and responses, so an unbounded table grows with traffic and retains user content indefinitely. |
| `GW42_MONITOR_INTERVAL` | `15` | Seconds between the monitor's readings of the engines and the Mac; at least 5. Services and client quotas are read every fourth time. |
| `GW42_MONITOR_RETENTION_DAYS` | `7` | Days the monitor's readings (the System page's charts) are kept. `0` keeps them all. Alerts are always kept for 90 days. |
| `TRUSTED_PROXIES` | _(empty)_ | Comma-separated list of IPs or CIDRs that may assert a caller's identity through `X-Forwarded-For`. When set, the header is walked from the closest hop toward the client (right to left) and the first entry not in the set is logged as the client — entries appended by a trusted proxy are believed, and a middle hop cannot launder a spoofed entry by appending itself. When empty, the first XFF entry is used as before. Log accuracy only — the result is never an authorization or rate-limit input. |

Gateway42 reads these from the process environment only — it does not parse a `.env` file. For the
installed service, set them in the LaunchAgent plist (see
[README_SERVICE.md](README_SERVICE.md#configuration)); `./install.sh` does not copy them from your shell.
When you start the gateway yourself, export them first:

```bash
export ADMIN_PASSWORD=your-admin-password
export PORT=4200
./gateway42
```

### Timeouts and limits

These are fixed in source rather than configured by environment variables. They are listed because
they determine observable behaviour:

| Setting | Value | Why |
| ------- | ----- | --- |
| Read header timeout | 10 s | Bounds slow-header attacks without limiting body upload time. |
| Idle timeout | 120 s | How long a keep-alive connection may sit unused. |
| Write timeout | **none** | Deliberate. Any fixed write deadline would kill a long generation mid-stream. |
| Upstream response headers | 30 s | An engine that accepts the connection but never answers is failed here. It applies before any body, so it also bounds how long a stream may take to *start*. For a non-streaming completion the headers arrive together with the finished answer, which caps that shape at 30 s of generation regardless of the budget below — the reason streaming is the better default. |
| Upstream stream idle | 60 s | The silence that marks a stream dead. Every chunk from the engine resets it, so a completion is cut for stalling, never for running long. |
| Upstream stream ceiling | 30 min | Backstop for an engine that dribbles bytes forever. A stream holds an engine slot for all of it, so this cannot simply be unbounded. |
| Upstream chat timeout | 600 s (`GW42_UPSTREAM_TIMEOUT`) | Whole-call budget for a non-streaming completion, embedding or pass-through call, which sends nothing until it is finished and so gives no progress signal to bound instead. No response-header limit applies to these calls. |
| Concurrency acquire wait | 250 ms | How long a request waits for an engine slot before `503`. |
| Shutdown drain | 30 s | In-flight requests finish before the process exits. |
| Engine probe cache | 10 s | How stale dashboard health and model lists may be. |
| Routing index cache | 60 s | Longer than the probe TTL on purpose: routing tolerates staleness better than a health display, and the index is invalidated explicitly on pull and delete. |
| Max stream line | 4 MiB | Upper bound on a single upstream NDJSON line or SSE frame. |
| Log queue depth | 1,024 entries | Beyond this, log entries are dropped rather than buffered. |


## Development

```bash
go build -o gateway42 .              # build
go test ./...                        # tests
go test -race -count=1 ./...         # tests with the race detector
go vet ./...                         # vet
gofmt -l .                           # formatting check (should print nothing)
golangci-lint run                    # full lint (config in .golangci.yml)
```

The race detector works without a C toolchain because the SQLite driver is pure Go.

### Test suite

| File | Covers |
| ---- | ------ |
| `config_test.go` (`internal/config`) | The default port, and that `install.sh` uses the same one. |
| `types_test.go` | The wire contract of bodies the gateway authors — the error envelope keeping a null `code`, `size` omitted when unknown. |
| `stream_test.go` | SSE passthrough unwrapping, terminal-chunk handling, audit text extraction. |
| `prompt_cache_test.go` | Prompt caching for Claude clients: the billing header stripped, upstream prefixes byte-identical across turns, engine cache hits reported as `cache_read_input_tokens`. |
| `limits_test.go` | `max_tokens` passed through unchanged, nothing invented when absent, the request-body bound, keep-alives holding the stream idle deadline. |
| `compat_gaps_test.go` | Engine errors passed on with their status (end to end, both APIs), `/v1/messages` failover, tool-result images, reasoning as thinking blocks, documents. |
| `thinking_context_embeddings_test.go` | The thinking switch sent to engines, effort, context windows in `/v1/models`, and `/v1/embeddings` against a fake engine. |
| `mcp_test.go` | Backend MCP tools against a fake oMLX: execution and round loop on both APIs, streaming and not (no call reaches the client; one id, finish and message; usage summed), client tools winning a clash, mixed rounds, the round limit, `GW42_MCP=off`, Anthropic MCP blocks and their history form, failing tools, and the relayed `/v1/mcp/*` endpoints. |
| `remaining_gaps_test.go` | Parameter forwarding (local-only ones withheld from the OpenAI API); the image fetcher's address guard and cache; pings, stop sequences and engine-backed `count_tokens`; every pass-through endpoint end to end; the header-limit split for non-streaming calls. |
| `recovery_test.go` | Panic recovery: the JSON envelope on `/v1/`, plain text on the admin UI, an SSE error frame when the response is already committed mid-stream, and that a committed body is never appended to. Also that the `statusRecorder` wrapper stays transparent about the writer's other interfaces — `Flusher`, `Hijacker` and `io.ReaderFrom` are not promoted through an embedded interface, so each is asserted and delegated to, including that a hijacked response gets no panic body appended to its raw protocol bytes. |
| `metrics_test.go` | That a recovered panic is counted, with the status the client actually saw; that a mid-stream panic counts as `200` and raises `gw42_panics_total`; that the in-flight gauge unwinds; that one `statusRecorder` is shared; and that a panicked request still produces an audit row. |
| `tmpl_render_check_test.go` | Every template renders against its real data shape, so a typo in an admin page is caught at test time rather than in the browser. Also checks that an engine's API key never reaches the settings page, that the header bar carries the brand and the logout exactly once with the sidebar keeping navigation and engine status, and that the stylesheet still defines the classes that markup uses. |
| `engine_config_test.go` | The migration of saved Ollama engines (URL assembly as the old adapter did it), the oMLX engine type, engine-edit merging (a blank key keeps the stored one), and oMLX engine selection for downloads and model actions. |
| `omlx_test.go` | oMLX model management against a fake oMLX admin API: load state on the settings page, Hugging Face search, download progress streamed from oMLX's task list (and its failures), load, unload and delete, and invalid actions never reaching the engine. |
| `brew_test.go` (`internal/host`), `engine_updates_test.go`, `engine_upgrade_test.go`, `engine_helpers_test.go` | Engine updates against a fake Homebrew: the daily check and its 24 hours, every state of the card, a box without internet, and an update that builds, restarts only what ran, and refuses what would get in its way. |
| `logging_test.go` | `LOG_LEVEL` parsing and `LOG_FILE` output, including not double-writing when stderr is already that file. |
| `tools_test.go` | Message fields kept through sanitising (tool calls, tool results, truncation only when `GW42_MAX_INPUT_LENGTH` is set). |
| `download_csrf_test.go` | A model download — a GET, so outside the CSRF middleware — is refused without the session's token; the old Ollama admin routes no longer route. |
| `alert_test.go` (`internal/alert`) | Every alert rule at and around its limit, and that a reading nobody could take leaves its alert as it was. |
| `monitor_test.go`, `sleep_test.go`, `diff_test.go` (`internal/monitor`) | One event per alert from start to end, the gap after a sleep or a restart, a stop, start or restart from the console told from an outage, readings that hover at a limit, probes without an answer, and a database that cannot be written. |
| `dailycheck_test.go`, `dashboard_check_test.go` | The dashboard's headline, actions and timeline; the 30-second refresh keeping the timeline the page opened with; the sidebar's count. |
| `live_test.go`, `splash_test.go`, `fit_test.go`, `storage_test.go` (`internal/omlx`) | What each loaded model is doing, Splash, whether a model fits and which one would be unloaded for it, and which models count as unused, each also against an older oMLX that reports less. Aliases and profiles count as use, a draft model is never suggested, and nothing is suggested for deletion without 30 days of history, with a long gap in it, or while a source that could show use was not read. |
| `diagnose_test.go` (`internal/diagnose`), `slow_test.go` | Every "Why is it slow?" rule at its limit, that an unknown reading never fires one, that speed is compared per model, and the two findings the dashboard shows. |
| `loggroup_test.go` (`internal/host`), `hints_test.go` | Log lines grouped by shape with keys masked first, and the line of advice beside an oMLX error. |
| `engines_live_test.go`, `engines_storage_test.go`, `stopcost_test.go` | The Overview's live rows and Splash card, the Disk space view, and what the Stop and Restart confirmations say, including when oMLX does not answer. |
| `system_test.go`, `svgchart_test.go`, `alert_settings_test.go` | The System page's readings, periods and filters; charts that break where nothing is known; the limits on the Settings page. |
| `help_page_test.go` | The Help page: the address clients should use, each alert's default limit as `internal/alert` has it, and every link within the page landing on a section. |
| `metrics_auth_test.go` | `/metrics` access by admin session and by `GW42_METRICS_TOKEN`, and that an unset token is not an open door. |
| `engine_save_test.go` | Against a real SQLite file: a failed read of the engine list aborts an add or remove instead of saving a list that drops every other engine. |
| `compat_request_test.go` | The OpenAI-compatible request body: an explicit `stream` boolean, sanitised messages, the parameter allow-list, and that a stream asks the engine for usage via `stream_options.include_usage` — with the client's own sub-fields carried through and the caller's decoded request left unmutated. |
| `probe_cache_test.go` | A probe or routing index computed before an invalidation is discarded, so a pull or delete is visible at once. |
| `stream_audit_test.go` | Streamed completions are audited with the text and tool calls the client received, including streams the client abandoned. |
| `stream_deadline_test.go` | The streaming bound: steady progress past what the old whole-stream cap allowed survives, while engine silence is cut at the idle gap; the overall ceiling fires despite progress; a client disconnect is never recorded as a timeout; a capped stream records `upstream_error`, marks its outcome, emits the error frame before `[DONE]`, and cancels the upstream read rather than being abandoned. |
| `logout_test.go` | Logout is a POST behind the CSRF check, not a GET any page could trigger. |
| `static_css_test.go` | No template contains a `<style>` block or `style` attribute, both layouts link the stylesheet, and the router serves it as `text/css`. |
| `compat_baseurl_test.go` | OpenAI-compatible base URLs work with or without `/v1` (a proxy prefix is kept), and Test all names the upstream status and guides an admin with nothing saved. |
| `engine_test_draft_test.go` | Test Connection builds the config the way saving would, so an edit with the API key left blank is tested with the stored key rather than an empty one. |
| `anthropic_test.go` | The Anthropic front-end: tool loops both ways, a tool-only turn keeping null content, `max_tokens`/bad-arguments handling, content-block sequencing across a stream, and error `type` names following the Anthropic vocabulary Claude Code switches on. |
| `request_detail_test.go` | The per-request detail collector: routing, timing and token facts reaching the log row, the time to the first token taken at the first real output rather than at the empty frame engines open a stream with, a request that never reaches a handler still producing one, `X-Request-ID` matching the stored id, and the migration that gives an existing database the detail columns and rebuilds its contentless FTS table. |
| `login_guard_test.go` | The admin login throttle: the lockout engaging on the fifth failure since the last success, its length doubling to the ceiling, a successful password clearing both the counter and an active lockout, and — through the real handler — a 429 with `Retry-After` that refuses even the correct password until the lockout passes, which is what keeps the PBKDF2 derive function from running at all. |
| `usage_test.go` | The token-usage panel, both halves: against a real SQLite file that the window and path filters hold, that an unresolved model falls back to the requested name, that a deleted client's history survives unregistered, and that zero-token requests are tallied as unreported rather than as free; then the grouping into per-client rows with ranked bars, and the dashboard rendering with a panel, without one, and with the aggregate unavailable. |
| `ratelimit_middleware_test.go` | The rate limit as middleware: a client over its per-minute limit gets `429` in the path's own error envelope — OpenAI's on the OpenAI routes, Anthropic's on the Anthropic routes — `/v1/models` is bounded like the completion routes rather than free to hammer, and `OPTIONS` preflights pass through. |
| `failover_test.go` | Engine failover: with two engines holding the same model, a primary at its concurrency cap falls through to the next holder — the audit row records which engine served — every holder at its cap is a `503` with `Retry-After`, and a model no probed engine has is a `404`. |
| `quota_test.go` | Daily token quotas: `0` is unlimited, a spent budget rejects with `429` before the body is read, the Anthropic route carries the same gate as the OpenAI one, and a failed quota query fails open rather than blocking traffic. |
| `whoami_test.go` | `GET /v1/whoami`: the identity fields — name, status, rate limit, key creation time — reported with exactly the field names the contract declares, and a `401` in the OpenAI envelope for a missing or invalid key. |
| `trusted_proxy_test.go` | `clientIP` with `TRUSTED_PROXIES` set: the XFF chain is walked right to left so a trusted hop cannot launder a spoofed left-side entry, a trusted CIDR covers every contained IP, a fully trusted chain falls back to the socket address, and an unset variable keeps the first-entry behavior. |
| `key_rotation_test.go` | API key rotation: the old key stops resolving the moment a rotation commits (even if cached) and the new key works on first use, a leftover legacy `api_key_rotations` row does not revive an old key, rotating an unknown user is an error, and an expired or unparseable expiry fails closed. |
| `password_change_test.go` | The forced password change: the well-known default is recognised, the flag redirects the dashboard to the change-password form while the Settings page — which hosts the form — stays reachable, and the panel serves normally once the flag is cleared. |
| `fts_consistency_test.go` | The startup FTS check: a drifted index is detected by comparing row counts against the source table and repaired in one transaction — `delete-all` plus the migration's backfill, since SQLite rejects the `rebuild` command on contentless tables — with searches serving the restored content afterwards; a consistent index is left alone. |
| `sqlite_maintenance_test.go` | The maintenance sweep: `PRAGMA optimize` runs on every pass, and `VACUUM` runs only when the freelist has grown past the 1,000-page threshold. |

The template test matters more than it sounds: `html/template` resolves field names at render time,
so a mistyped `{{.FieldName}}` is invisible until someone loads the page.

`metrics_test.go` drives requests through `middlewareChain` — the same slice the router applies —
rather than a hand-rebuilt copy of it, so reordering metrics and recovery fails the suite instead of
silently reopening the gap they were ordered to close.

### Continuous integration

`.github/workflows/ci.yml` runs build, vet, `gofmt`, tests with `-race`, `golangci-lint`, and a
`go mod tidy` idempotency check. A separate macOS job validates the shell scripts with `bash -n` and
the launchd plist that `install.sh` writes with `plutil -lint`, which needs macOS tooling.

### Source layout

`main.go` embeds the console's assets and wires the components together; everything else lives in
packages under `internal/`. Each component receives what it needs through an `Options` struct, so
there is no shared package state, and each package's tests sit beside its code.

| Package | Responsibility |
| ------- | -------------- |
| `.` (`main.go`) | Embedded assets, the routing table, the middleware chain (`middlewareChain`), background tasks, server lifecycle and graceful shutdown. |
| `internal/api` | The client-facing `/v1` API (`api.Server`): the OpenAI-compatible handlers, the Anthropic Messages API and its streaming block sequencer, backend MCP tools, embeddings, the passthrough paths, remote-image inlining, and the API's middlewares (CORS, API-key auth, per-user rate limiting, request logging). |
| `internal/web` | The admin console (`web.Server`): page handlers, cookie sessions and flash messages, CSRF, the login throttle, oMLX model management pages, the dashboard's daily check, usage and quota panels, and the System page with its charts. |
| `internal/engine` | Engines (`engine.Registry`): the `Engine` interface and its adapter, HTTP clients, stream deadlines, the probe cache, model-name routing with failover order, the Ollama migration, and the oMLX client calls. |
| `internal/omlx` | The client for oMLX's own API: live overview, models, whether one fits and what it takes on disk, usage, server settings and their snapshots, with short-lived caching. |
| `internal/diagnose` | The "Why is it slow?" rules: which readings explain slowness, with evidence and advice. No I/O. |
| `internal/host` | The Mac that gateway42 shares with oMLX: CPU, GPU, memory, disk and thermal readings, the oMLX server log and its repeated problems, and the launchd supervisor that runs oMLX. |
| `internal/monitor` | The background monitor: reads the engines and the Mac every 15 seconds, keeps the readings and the alert timeline in the store, and hands the pages the latest of both. |
| `internal/alert` | The alert rules: thresholds and which readings cross them. No I/O. |
| `internal/store` | SQLite (`store.Store`): schema and migrations, both connection pools, users and keys, settings, the batched async log writers, usage and quota queries, the monitor's readings and alerts, FTS5 and its consistency check, retention pruning and maintenance. |
| `internal/auth` | Password hashing, API-key generation and hashing, key expiry, input validation. |
| `internal/config` | Settings read from the environment. |
| `internal/reqlog` | The per-request detail collector handlers fill and the request log reads. |
| `internal/httpx` | The shared status recorder, panic recovery and client-IP resolution. |
| `internal/metrics` | Prometheus collectors, the path bucketer and the `/metrics` handler. |
| `internal/logging` | The `slog` handler chain and the in-memory buffer behind the Logs page's Gateway source. |
| `internal/ratelimit` | Per-user token buckets. |
| `internal/wire` | Typed structs for the response bodies Gateway42 authors. |

Templates, static images and the stylesheet are compiled into the binary with `embed.FS`, so
deployment is a single file with no asset directory to ship alongside it.

All page styling lives in one file, `static/gateway42.css`, served at `/static/gateway42.css` and
linked by both layouts (`base.html` and the standalone `login.html`). Templates carry no `<style>`
blocks or `style` attributes, and `internal/web/static_css_test.go` keeps it that way. Two cascade rules to keep in
mind when editing it:

- **Nothing loads from another host.** A box may run on a customer network without internet, so
  fonts (`static/fonts.css`, Poppins) and Tailwind (`static/tailwind.css`, compiled ahead of time)
  are served by the gateway itself; `internal/web/offline_assets_test.go` fails on any CDN link.
  After adding a Tailwind class to a template, run `scripts/build-assets.sh` (needs Node and
  internet, on a developer machine) and commit the regenerated `static/tailwind.css`.
- **The `<link>` must stay above Tailwind's.** `tailwind.css` loads last, after ours, as the Play CDN
  used to append it, so its preflight wins ties with equally specific selectors. Scope a rule
  (`.help-section code`, not `code`) rather than relying on order.
- **The login page shares the file.** Its differences are scoped under `body.login-page`, including
  undoing base rules it never had (the card hover glow, `.btn` line-height).
- **`--header-h` must equal the bar's real height.** The sidebar hangs off it
  (`top: var(--header-h)`, `height: calc(100vh - var(--header-h))`), and so does the shell's
  `min-height`. The bar is 48px — a 40px logo plus the 4px padding on each side of `.header-inner`.
  A token that no longer exists, or a logo resized without updating it, fails silently in a
  particular way worth knowing: `calc()` against an undefined custom property is invalid at
  computed-value time, so `height` and `top` fall back to `auto`, and a `position: sticky` sidebar
  with `top: auto` behaves as static — the rail scrolls off the top and stops short of the bottom on
  the pages long enough to scroll. Nothing in the test suite catches the value being wrong; only
  measuring the rendered bar does.


## Known Design Constraints

This gateway intentionally does not handle:

| Scenario | Outcome |
| -------- | ------- |
| Hundreds of concurrent users | Inference starvation |
| Public internet traffic | Rate-limited / denied |
| Large file uploads | GPU contention |
| Unbounded token use (the default — quotas are opt-in) | Latency spikes, unless a daily token quota is set for the user |

These are deliberate design boundaries, not bugs.
