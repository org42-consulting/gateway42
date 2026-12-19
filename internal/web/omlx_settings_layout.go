package web

import "strings"

// The oMLX Settings card lays the settings out the way oMLX's own Settings page
// does: in its sections, in its order, with a plain name, a one-line
// explanation and a fitting control for each. omlxLayout is that table. A
// setting gateway42 can save that the table does not name lands at the end of
// Advanced under a tidied name; one it cannot save is not shown at all.

// settingSpec is one row of the table. Control is "switch", "choice",
// "select", "model", "number", "text" or "secret"; empty takes it from the
// value. Options are the choices of a choice or select row.
type settingSpec struct {
	Path, Label, Hint, Control, Unit, Placeholder string
	Options                                       []ConfigOption
}

// sectionSpec is one section of the table. Icon is the path data of its
// stroke icon on a 24×24 box.
type sectionSpec struct {
	ID, Title, Desc, Icon string
	Rows                  []settingSpec
}

// same returns options whose labels are their values.
func same(vals ...string) []ConfigOption {
	out := make([]ConfigOption, len(vals))
	for i, v := range vals {
		out[i] = ConfigOption{Value: v, Label: v}
	}
	return out
}

// pairs returns options from value, label pairs.
func pairs(vl ...string) []ConfigOption {
	out := make([]ConfigOption, 0, len(vl)/2)
	for i := 0; i+1 < len(vl); i += 2 {
		out = append(out, ConfigOption{Value: vl[i], Label: vl[i+1]})
	}
	return out
}

const proxyExample = "http://proxy.example:8080"

var omlxLayout = []sectionSpec{
	{ID: "server", Title: "Server", Desc: "Address, port and log", Icon: "M4 4h16v6H4zM4 14h16v6H4zM8 7h.01M8 17h.01", Rows: []settingSpec{
		{Path: "server.host", Label: "Listen on", Control: "select", Hint: "Who can reach oMLX directly, without gateway42.",
			Options: pairs("127.0.0.1", "This Mac only (127.0.0.1)", "0.0.0.0", "Local network (0.0.0.0)")},
		{Path: "server.port", Label: "Port", Control: "number", Hint: "The engine's connection above must use the same port."},
		{Path: "server.log_level", Label: "Log level", Control: "select", Hint: "How much oMLX writes to its log.",
			Options: same("trace", "debug", "info", "warning", "error", "critical")},
		{Path: "server.max_audio_upload_size", Label: "Largest audio upload", Control: "text", Hint: "The biggest file a transcription request may send, such as 100MB."},
	}},
	{ID: "model", Title: "Model", Desc: "Where models are found and how they are listed", Icon: "M12 3l8 4.5v9L12 21l-8-4.5v-9zM12 12l8-4.5M12 12v9M12 12L4 7.5", Rows: []settingSpec{
		{Path: "model.model_dirs", Label: "Model folders", Control: "text", Hint: "Folders oMLX looks in, separated by commas. Empty: ~/.omlx/models."},
		{Path: "model.model_fallback", Label: "Fall back to the default model", Control: "switch", Hint: "Answer with the default model when a request names one that is not here."},
		{Path: "model.hide_helper_models", Label: "Hide helper models", Control: "switch", Hint: "Leave draft and assistant models out of the list clients see."},
		{Path: "huggingface.hf_cache_enabled", Label: "Use the Hugging Face cache", Control: "switch", Hint: "Also find MLX models in the standard Hugging Face download folder."},
		{Path: "huggingface.endpoint", Label: "Hugging Face address", Control: "text", Hint: "Where downloads from Hugging Face come from. Change it only for a mirror."},
		{Path: "modelscope.endpoint", Label: "ModelScope address", Control: "text", Hint: "The same, for downloads from ModelScope."},
	}},
	{ID: "resources", Title: "Resource management", Desc: "Memory guard, requests at once and idle models", Icon: "M4 16a8 8 0 1 1 16 0M12 16l4-5", Rows: []settingSpec{
		{Path: "memory.prefill_memory_guard", Label: "Memory guard", Control: "switch", Hint: "Pause long prompts and unload the least-used models before memory runs out."},
		{Path: "memory.memory_guard_tier", Label: "Memory guard level", Control: "choice", Hint: "How much memory stays free for other apps.",
			Options: pairs("safe", "Safe", "balanced", "Balanced", "aggressive", "Aggressive", "custom", "Custom")},
		{Path: "memory.memory_guard_custom_ceiling_gb", Label: "Custom ceiling", Control: "number", Unit: "GB", Placeholder: "None", Hint: "Only used with the Custom level."},
		{Path: "scheduler.max_concurrent_requests", Label: "Requests at once", Control: "number", Hint: "More raises throughput but uses more memory."},
		{Path: "scheduler.embedding_batch_size", Label: "Embedding batch size", Control: "number", Hint: "Texts embedded in one pass. More is faster but uses more memory."},
		{Path: "scheduler.chunked_prefill", Label: "Chunked prefill", Control: "switch", Hint: "Let other replies continue while a long prompt is read."},
		{Path: "scheduler.prefill_priority", Label: "Long prompts", Control: "choice", Hint: "Max context accepts longer prompts at a slower prefill; Full speed keeps prefill fast and refuses prompts that would not fit.",
			Options: pairs("context", "Max context", "speed", "Full speed")},
		{Path: "idle_timeout.idle_timeout_seconds", Label: "Unload idle models after", Control: "select", Hint: "A model's own setting overrides this.",
			Options: pairs("", "Never", "300", "5 minutes", "900", "15 minutes", "1800", "30 minutes", "3600", "1 hour", "14400", "4 hours")},
	}},
	{ID: "cache", Title: "Cache", Desc: "Prompt cache in memory and on the SSD", Icon: "M5 6c0-1.7 3.1-3 7-3s7 1.3 7 3-3.1 3-7 3-7-1.3-7-3zM5 6v12c0 1.7 3.1 3 7 3s7-1.3 7-3V6M5 12c0 1.7 3.1 3 7 3s7-1.3 7-3", Rows: []settingSpec{
		{Path: "cache.enabled", Label: "Prompt cache", Control: "switch", Hint: "Reuse the work on earlier prompts, so repeated context answers faster."},
		{Path: "cache.hot_cache_max_size", Label: "Memory cache size", Control: "text", Hint: "Prompt cache kept in memory, such as 8GB. 0 turns it off."},
		{Path: "cache.hot_cache_only", Label: "Memory only", Control: "switch", Hint: "Write nothing to the SSD; the cache is cleared on restart."},
		{Path: "cache.ssd_cache_dir", Label: "SSD cache folder", Control: "text"},
		{Path: "cache.ssd_cache_max_size", Label: "SSD cache size", Control: "text", Hint: "Such as 200GB. auto sizes it from the free space."},
	}},
	{ID: "sampling", Title: "Generation defaults", Desc: "Used when a request does not say", Icon: "M4 6h16M4 12h16M4 18h16M15 4v4M9 10v4M17 16v4", Rows: []settingSpec{
		{Path: "sampling.max_context_window_policy", Label: "Context window cap", Control: "number", Unit: "tokens", Placeholder: "None", Hint: "Upper limit for models whose context length is known. Empty: no cap."},
		{Path: "sampling.max_context_window", Label: "Fallback context window", Control: "number", Unit: "tokens", Hint: "For models that do not say how much context they support."},
		{Path: "sampling.max_tokens", Label: "Longest reply", Control: "number", Unit: "tokens"},
		{Path: "sampling.temperature", Label: "Temperature", Control: "number", Hint: "0 is predictable; higher is more varied."},
		{Path: "sampling.top_p", Label: "Top P", Control: "number", Hint: "Nucleus sampling threshold."},
		{Path: "sampling.top_k", Label: "Top K", Control: "number", Hint: "0 turns it off."},
		{Path: "sampling.repetition_penalty", Label: "Repetition penalty", Control: "number", Hint: "1 turns it off."},
	}},
	{ID: "apps", Title: "Applications", Desc: "Which model Claude Code, Codex and seven other tools use", Icon: "M4 4h6v6H4zM14 4h6v6h-6zM4 14h6v6H4zM14 14h6v6h-6z", Rows: []settingSpec{
		{Path: "claude_code.mode", Label: "Claude Code", Control: "choice", Hint: "Send Claude Code to this oMLX, or leave it on the Claude subscription.",
			Options: pairs("cloud", "Claude subscription", "local", "This oMLX")},
		{Path: "claude_code.opus_model", Label: "Claude Code · Opus", Control: "model"},
		{Path: "claude_code.sonnet_model", Label: "Claude Code · Sonnet", Control: "model"},
		{Path: "claude_code.haiku_model", Label: "Claude Code · Haiku", Control: "model"},
		{Path: "claude_code.desktop_enabled", Label: "Claude Desktop names", Control: "switch", Hint: "Also answer to claude-opus, claude-sonnet and claude-haiku, for Claude Desktop."},
		{Path: "integrations.codex_model", Label: "Codex", Control: "model"},
		{Path: "integrations.opencode_model", Label: "OpenCode", Control: "model"},
		{Path: "integrations.openclaw_model", Label: "OpenClaw", Control: "model"},
		{Path: "integrations.openclaw_tools_profile", Label: "OpenClaw tools", Control: "text", Hint: "The tool set OpenClaw gets, such as coding."},
		{Path: "integrations.hermes_model", Label: "Hermes Agent", Control: "model"},
		{Path: "integrations.pi_model", Label: "Pi", Control: "model"},
		{Path: "integrations.vibe_model", Label: "Mistral Vibe", Control: "model"},
		{Path: "integrations.copilot_model", Label: "Copilot CLI", Control: "model"},
		{Path: "integrations.dsh_model", Label: "DeepSeek Harness", Control: "model"},
	}},
	{ID: "markitdown", Title: "MarkItDown", Desc: "Turn PDF, Word and PowerPoint attachments into text", Icon: "M7 3h7l5 5v13H7zM14 3v5h5M10 13h6M10 17h6", Rows: []settingSpec{
		{Path: "integrations.markitdown_enabled", Label: "Convert attachments", Control: "switch", Hint: "Turn supported documents into text before the model reads them."},
		{Path: "integrations.markitdown_expose_model", Label: "Show as a model", Control: "switch", Hint: "List MarkItDown as a model, for direct conversion requests."},
		{Path: "integrations.markitdown_max_file_size_mb", Label: "Largest file", Control: "number", Unit: "MB", Hint: "Larger attachments are refused before conversion."},
		{Path: "integrations.markitdown_max_files_per_request", Label: "Files per request", Control: "number"},
		{Path: "integrations.markitdown_pdf_processing_engine", Label: "PDF reader", Control: "text", Hint: "markitdown, or the name of an OCR engine. Scanned PDFs fail with markitdown, and tables may come out wrong."},
	}},
	{ID: "websearch", Title: "Web search", Desc: "The search tool chat models can call", Icon: "M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18zM3 12h18M12 3c2.5 3 2.5 15 0 18M12 3c-2.5 3-2.5 15 0 18", Rows: []settingSpec{
		{Path: "integrations.web_search_provider", Label: "Search provider", Control: "select", Hint: "DDGS needs no key.",
			Options: pairs("ddgs", "DDGS (all engines)", "ddgs_custom", "DDGS (chosen engines)", "duckduckgo", "DuckDuckGo", "brave", "Brave", "searxng", "SearXNG")},
		{Path: "integrations.web_search_ddgs_backends", Label: "DDGS engines", Control: "text", Hint: "Only for DDGS (chosen engines): names separated by commas."},
		{Path: "integrations.web_search_brave_api_key", Label: "Brave API key", Control: "secret", Hint: "Only for Brave."},
		{Path: "integrations.web_search_searxng_url", Label: "SearXNG address", Control: "text", Hint: "Only for SearXNG."},
		{Path: "integrations.web_search_max_results", Label: "Results per search", Control: "number", Hint: "1 to 10."},
		{Path: "integrations.web_search_content_mode", Label: "Result content", Control: "choice", Hint: "Snippets keep the prompt small; full pages fetch each result.",
			Options: pairs("snippet", "Snippets", "full", "Full pages")},
		{Path: "integrations.web_search_content_truncate", Label: "Shorten pages", Control: "switch", Hint: "Cut full pages to the length below."},
		{Path: "integrations.web_search_content_max_chars", Label: "Longest page", Control: "number", Unit: "characters"},
	}},
	{ID: "splash", Title: "Splash", Desc: "The second inference engine some models run on", Icon: "M13 3L5 14h6l-1 7 8-11h-6z", Rows: []settingSpec{
		{Path: "integrations.splash_path", Label: "Splash program", Control: "text", Placeholder: "Found automatically", Hint: "Empty: found automatically."},
		{Path: "integrations.splash_kv_format", Label: "KV cache precision", Control: "choice", Hint: "int8 holds about twice the context of bf16 in the same memory.",
			Options: same("int8", "bf16", "nvfp4")},
		{Path: "integrations.splash_max_memory_gb", Label: "Memory limit", Control: "number", Unit: "GB", Placeholder: "Auto", Hint: "Empty: enough for the model's full context."},
		{Path: "integrations.splash_ssd_cache_gb", Label: "SSD cache", Control: "number", Unit: "GB", Placeholder: "Auto", Hint: "For each Splash model. Empty uses the oMLX SSD cache size; 0 turns it off."},
		{Path: "integrations.splash_ane_prefill", Label: "Neural Engine prefill", Control: "switch", Hint: "Read part of long prompts on the Neural Engine when that is faster."},
	}},
	{ID: "mcp", Title: "MCP", Desc: "Tools from MCP servers", Icon: "M9 3v5M15 3v5M7 8h10v4a5 5 0 0 1-10 0zM12 17v4", Rows: []settingSpec{
		{Path: "mcp.config_path", Label: "MCP config file", Control: "text", Placeholder: "Path to the MCP config"},
		{Path: "mcp.expose_tools", Label: "Offer MCP tools to clients", Control: "switch", Hint: "Add oMLX's MCP tools to chat requests. Turn it off when a client brings its own."},
	}},
	{ID: "usage", Title: "Usage history", Desc: "oMLX's own hourly token counts", Icon: "M3 12a9 9 0 1 0 3-6.7L3 8M3 3v5h5M12 7v5l3 2", Rows: []settingSpec{
		{Path: "usage.usage_history", Label: "Record usage history", Control: "switch", Hint: "Turning it off keeps the history so far."},
	}},
	{ID: "network", Title: "Network", Desc: "A proxy for downloads and web search", Icon: "M5 9h4v6H5zM15 3h4v6h-4zM15 15h4v6h-4zM9 12h3M12 6v12M12 6h3M12 18h3", Rows: []settingSpec{
		{Path: "network.http_proxy", Label: "HTTP proxy", Control: "text", Placeholder: proxyExample},
		{Path: "network.https_proxy", Label: "HTTPS proxy", Control: "text", Placeholder: proxyExample},
		{Path: "network.no_proxy", Label: "No proxy for", Control: "text", Hint: "Host names separated by commas."},
		{Path: "network.ca_bundle", Label: "CA bundle", Control: "text", Hint: "A PEM file, for a network that inspects TLS."},
	}},
	{ID: "advanced", Title: "Advanced", Desc: "Tuning most boxes never need", Icon: "M4 7h10M18 7h2M4 17h4M12 17h8M16 4v6M10 14v6", Rows: []settingSpec{
		{Path: "server.server_aliases", Label: "Other names", Control: "text", Hint: "Host names oMLX also answers to, separated by commas."},
		{Path: "server.sse_keepalive_mode", Label: "Stream keep-alive", Control: "choice", Options: pairs("chunk", "Chunk", "comment", "Comment", "off", "Off")},
		{Path: "server.burst_decode_mode", Label: "Burst decode", Control: "choice",
			Options: pairs("off", "Off", "light", "Light", "balanced", "Balanced", "aggressive", "Aggressive")},
		{Path: "server.gpu_keep_warm_interval", Label: "Keep the GPU warm every", Control: "number", Unit: "s", Hint: "Keeps the GPU out of its idle state between requests. 0 turns it off."},
		{Path: "server.preserve_mid_system_cache", Label: "Keep mid-prompt system cache", Control: "switch"},
		{Path: "server.distributed_inference_enabled", Label: "Distributed inference", Control: "switch"},
		{Path: "server.auto_start_on_launch", Label: "Start on launch", Control: "switch"},
		{Path: "scheduler.decode_fairness", Label: "Decode fairness", Control: "switch"},
		{Path: "model.model_dir", Label: "Model folder (old setting)", Control: "text", Hint: "Replaced by Model folders; kept for older setups."},
		{Path: "cache.hot_cache_write_through", Label: "Copy the memory cache to the SSD", Control: "switch", Hint: "Keep recent blocks in memory and also write them to the SSD straight away."},
		{Path: "cache.ane_compile_cache", Label: "Neural Engine compile cache", Control: "switch", Hint: "Reuse compiled Neural Engine programs across restarts."},
		{Path: "cache.initial_cache_blocks", Label: "Initial cache blocks", Control: "number", Hint: "Grows as needed."},
		{Path: "cache.gdn_snapshot_storage", Label: "GDN snapshot storage"},
		{Path: "cache.gdn_ssd_split_enabled", Label: "GDN SSD split"},
		{Path: "cache.gdn_ssd_pending_max_size", Label: "GDN pending SSD size"},
		{Path: "cache.gdn_sidecar_precision", Label: "GDN sidecar precision"},
	}},
}

// omlxHidden are settings that only change oMLX's own pages.
var omlxHidden = map[string]bool{"ui.language": true, "ui.dashboard_layout": true}

// omlxSectionLinks lists every section of the table, for the Settings tab's
// left menu.
func omlxSectionLinks() []ConfigSection {
	out := make([]ConfigSection, len(omlxLayout))
	for i, s := range omlxLayout {
		out[i] = ConfigSection{ID: s.ID, Title: s.Title}
	}
	return out
}

// settingSpecOf returns the table's row for path.
func settingSpecOf(path string) (settingSpec, bool) {
	for _, s := range omlxLayout {
		for _, r := range s.Rows {
			if r.Path == path {
				return r, true
			}
		}
	}
	return settingSpec{}, false
}

// settingLabel names a setting for the admin: the table's name, else its
// tidied code name.
func settingLabel(path string) string {
	if r, ok := settingSpecOf(path); ok {
		return r.Label
	}
	return tidyLabel(path)
}

// tidyLabel turns "server.some_new_setting" into "Some new setting".
func tidyLabel(path string) string {
	leaf := strings.ReplaceAll(path[strings.LastIndex(path, ".")+1:], "_", " ")
	if leaf == "" {
		return path
	}
	return strings.ToUpper(leaf[:1]) + leaf[1:]
}
