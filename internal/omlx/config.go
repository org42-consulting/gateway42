package omlx

// oMLX's global settings: flattening and redaction, diffs, the mapping from
// GET paths to POST fields, restore plans, and what may be edited and how.
// Ported from omlx-manager's cfgsnap (its snapshot file storage is not:
// gateway42 keeps snapshots in its database). Snapshots never hold a secret:
// secrets are redacted when a snapshot is taken, and a restore never writes
// one.

import (
	"fmt"
	"math"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Flat is a settings object as dotted-path leaves: "sampling.temperature": 0.6.
// Lists and objects the API treats as one value stay whole.
type Flat map[string]any

// Redacted replaces a secret value. It is never restored.
const Redacted = "<redacted>"

// ignoredPrefixes are not configuration: section "system" is live memory
// statistics, "external_engines" is detection of installed tools, and "auth"
// holds the API keys and sub-keys (which have their own screen and must not be
// rolled back by accident).
var ignoredPrefixes = []string{"system.", "external_engines.", "auth."}

// ignoredPaths are derived by the server from other settings.
var ignoredPaths = map[string]bool{
	"base_path":                           true, // a startup argument; the write API has no field for it
	"cache.ssd_cache_auto_size_bytes":     true,
	"cache.ssd_cache_unavailable":         true,
	"model.effective_model_dirs":          true,
	"huggingface.hf_cache_path":           true,
	"server.distributed_inference_active": true, // runtime state; the setting is distributed_inference_enabled
}

// secretName matches the END of a setting's name, so "web_search_brave_api_key"
// and "access_token" are secrets but "max_tokens" (a count) is not.
var secretName = regexp.MustCompile(`(?i)(api[_-]?keys?|(secret|private|access|auth|signing|encryption)[_-]?keys?|secrets?|passw(or)?ds?|passphrase|(^|[_-])token)$`)

// urlCredentials matches a URL with a password in its user-info part, such as
// a proxy "http://user:pass@host:3128". No key name says it is a secret.
var urlCredentials = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*://[^/?#\s@]*:[^/?#\s@]+@`)

// redactValue returns v with secrets removed from anything nested in it: lists
// stay whole when flattened, so objects inside them are not reached by the
// path-based name check. It never modifies v.
func redactValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, c := range x {
			if s, isStr := c.(string); secretName.MatchString(k) && c != nil && (!isStr || s != "") {
				out[k] = Redacted
				continue
			}
			out[k] = redactValue(c)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, c := range x {
			out[i] = redactValue(c)
		}
		return out
	case string:
		if urlCredentials.MatchString(x) {
			return Redacted
		}
	}
	return v
}

// Normalize flattens a decoded settings object, drops what is not
// configuration, and redacts secrets by name.
func Normalize(raw map[string]any) Flat {
	out := Flat{}
	flatten("", raw, out)
	for p := range out {
		if ignoredPaths[p] {
			delete(out, p)
			continue
		}
		for _, pre := range ignoredPrefixes {
			if strings.HasPrefix(p, pre) {
				delete(out, p)
			}
		}
	}
	for p, v := range out {
		segs := strings.Split(p, ".")
		last := segs[len(segs)-1]
		if secretName.MatchString(last) {
			if s, ok := v.(string); ok && s == "" {
				continue // an empty secret is not a secret
			}
			if v != nil {
				out[p] = Redacted
			}
			continue
		}
		// A string under a secret-named parent ("api_keys": {"brave": "...."}).
		if s, ok := v.(string); ok && s != "" {
			hidden := false
			for _, seg := range segs[:len(segs)-1] {
				if secretName.MatchString(seg) {
					hidden = true
				}
			}
			if hidden {
				out[p] = Redacted
				continue
			}
		}
		out[p] = redactValue(v)
	}
	return out
}

func flatten(prefix string, v any, out Flat) {
	m, ok := v.(map[string]any)
	if !ok || (prefix != "" && len(m) == 0) {
		if prefix != "" {
			out[prefix] = v
		}
		return
	}
	for k, c := range m {
		p := k
		if prefix != "" {
			p = prefix + "." + k
		}
		flatten(p, c, out)
	}
}

// Change is one setting that differs between two snapshots.
type Change struct {
	Path string
	Old  any // value in the first argument; nil with Kind "added"
	New  any // value in the second argument; nil with Kind "removed"
	Kind string
}

// Diff lists what changed going from a to b, sorted by path.
func Diff(a, b Flat) []Change {
	var out []Change
	for p, av := range a {
		bv, ok := b[p]
		switch {
		case !ok:
			out = append(out, Change{p, av, nil, "removed"})
		case !reflect.DeepEqual(av, bv):
			out = append(out, Change{p, av, bv, "changed"})
		}
	}
	for p, bv := range b {
		if _, ok := a[p]; !ok {
			out = append(out, Change{p, nil, bv, "added"})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// Skip is a difference a restore will not apply, and why.
type Skip struct {
	Path   string
	Reason string
}

// neverRestore are settings a rollback must not touch on its own: changing the
// bind address or port can lock you out of the server and takes a restart.
var neverRestore = map[string]string{
	"server.host": "network binding needs a restart; change it deliberately",
	"server.port": "network binding needs a restart; change it deliberately",
}

// writable is every field the server's POST /admin/api/global-settings accepts
// (its GlobalSettingsRequest schema, minus the auth fields, which are never
// part of a snapshot). A setting that maps to none of these cannot be restored.
var writable = map[string]bool{}

func init() {
	for _, f := range strings.Fields(`
host port log_level server_aliases sse_keepalive_mode auto_start_on_launch burst_decode_mode
preserve_mid_system_cache gpu_keep_warm_interval distributed_inference_enabled max_audio_upload_size
model_dirs model_dir model_fallback hide_helper_models
memory_prefill_memory_guard memory_guard_tier memory_guard_custom_ceiling_gb
max_concurrent_requests embedding_batch_size chunked_prefill prefill_priority decode_fairness
cache_enabled ssd_cache_dir ssd_cache_max_size hot_cache_only hot_cache_write_through ane_compile_cache
gdn_snapshot_storage gdn_ssd_split_enabled gdn_ssd_pending_max_size gdn_sidecar_precision
hot_cache_max_size initial_cache_blocks mcp_config mcp_expose_tools usage_history
hf_endpoint hf_cache_enabled ms_endpoint
network_http_proxy network_https_proxy network_no_proxy network_ca_bundle
sampling_max_context_window sampling_max_context_window_policy sampling_max_tokens sampling_temperature
sampling_top_p sampling_top_k sampling_repetition_penalty
claude_code_mode claude_code_opus_model claude_code_sonnet_model claude_code_haiku_model claude_code_desktop_enabled
integrations_copilot_model integrations_codex_model integrations_opencode_model integrations_openclaw_model
integrations_hermes_model integrations_pi_model integrations_vibe_model integrations_dsh_model
integrations_openclaw_tools_profile
markitdown_enabled markitdown_expose_model markitdown_max_file_size_mb markitdown_max_files_per_request
markitdown_pdf_processing_engine
web_search_provider web_search_brave_api_key web_search_searxng_url web_search_ddgs_backends
web_search_max_results web_search_content_mode web_search_content_truncate web_search_content_max_chars
splash_path splash_kv_format splash_max_memory_gb splash_ssd_cache_gb splash_ane_prefill
ui_language ui_dashboard_layout idle_timeout_seconds`) {
		writable[f] = true
	}
}

// PostField maps a path as GET reports it ("memory.prefill_memory_guard") to the
// field name POST expects ("memory_prefill_memory_guard"). The two spell some
// settings differently. ok is false when no writable field corresponds.
func PostField(path string) (string, bool) {
	sec, field, found := strings.Cut(path, ".")
	if !found {
		return "", false
	}
	var name string
	switch sec {
	case "server", "model", "scheduler", "usage", "idle_timeout":
		name = field
	case "memory":
		if field == "prefill_memory_guard" {
			name = "memory_prefill_memory_guard"
		} else {
			name = field
		}
	case "cache":
		if field == "enabled" {
			name = "cache_enabled"
		} else {
			name = field
		}
	case "mcp":
		name = map[string]string{"config_path": "mcp_config", "expose_tools": "mcp_expose_tools"}[field]
	case "huggingface":
		if field == "endpoint" {
			name = "hf_endpoint"
		} else {
			name = field
		}
	case "modelscope":
		if field == "endpoint" {
			name = "ms_endpoint"
		}
	case "network", "sampling", "claude_code", "ui":
		name = sec + "_" + field
	case "integrations":
		// Some integration settings are posted with the section prefix
		// (integrations_codex_model), others without (markitdown_enabled).
		// Which is which is the server's choice, so ask the writable list
		// rather than guessing from the name.
		name = "integrations_" + field
		if !writable[name] {
			name = field
		}
	}
	return name, name != "" && writable[name]
}

// IsSecretPath reports a setting whose name, or a parent's, marks it secret:
// such a value is never stored, shown in clear, or restored.
func IsSecretPath(path string) bool {
	for _, seg := range strings.Split(path, ".") {
		if secretName.MatchString(seg) {
			return true
		}
	}
	return false
}

// RestorePlan works out what putting the live settings back to snap would do.
// body is the POST payload (only the fields that differ); apply lists them for
// the confirm dialog; skipped lists differences it will not touch and why.
func RestorePlan(snap, live Flat) (body map[string]any, apply []Change, skipped []Skip) {
	body = map[string]any{}
	for _, c := range Diff(snap, live) { // Old = snapshot value, New = live value
		if c.Kind == "added" {
			continue // the server gained this setting after the snapshot; leave it
		}
		want := c.Old
		if why, no := neverRestore[c.Path]; no {
			skipped = append(skipped, Skip{c.Path, why})
			continue
		}
		if IsSecretPath(c.Path) || c.Old == Redacted || c.New == Redacted {
			skipped = append(skipped, Skip{c.Path, "secret; never stored, never restored"})
			continue
		}
		field, ok := PostField(c.Path)
		if !ok {
			skipped = append(skipped, Skip{c.Path, "the server does not accept this setting"})
			continue
		}
		if field == "host" || field == "port" {
			// Binding is judged by what would be posted, not by the GET path.
			skipped = append(skipped, Skip{c.Path, neverRestore["server.port"]})
			continue
		}
		if want == nil {
			skipped = append(skipped, Skip{c.Path, "was unset; the API treats null as 'leave unchanged'"})
			continue
		}
		body[field] = want
		apply = append(apply, Change{c.Path, c.New, want, "restore"})
	}
	return body, apply, skipped
}

// Editable lists the settings that can be changed through the API: those with a
// writable field that are not secrets. Sorted by path.
func Editable(live Flat) []string {
	var out []string
	for p, v := range live {
		if s, ok := v.(string); ok && s == Redacted {
			continue
		}
		if _, ok := PostField(p); ok {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

// restartPaths are changes the server only applies after a restart (its own
// documentation and admin page: network binding, the MCP config path, the
// memory guard, memory-only cache and the Neural Engine compile cache).
var restartPaths = map[string]bool{
	"server.host": true, "server.port": true, "mcp.config_path": true,
	"memory.prefill_memory_guard": true, "cache.hot_cache_only": true, "cache.ane_compile_cache": true,
}

// NeedsRestart reports whether a change to path only takes effect on restart.
func NeedsRestart(path string) bool { return restartPaths[path] }

// Risky returns a warning for settings where a wrong value can lock you out or
// break the server, or "" for ordinary ones.
func Risky(path string) string {
	switch path {
	case "server.host", "server.port":
		return "A wrong address or port locks out gateway42 and every client until it is fixed."
	case "model.model_dir", "model.model_dirs":
		return "Models are found here: a wrong folder makes them all disappear."
	case "cache.ssd_cache_dir":
		return "In a new folder the cache starts again from empty."
	}
	return ""
}

// clearable are settings oMLX clears when it is sent null: its request model
// reads which fields were sent, and these are optional there.
var clearable = map[string]bool{
	"claude_code.opus_model": true, "claude_code.sonnet_model": true, "claude_code.haiku_model": true,
	"integrations.codex_model": true, "integrations.opencode_model": true, "integrations.openclaw_model": true,
	"integrations.hermes_model": true, "integrations.pi_model": true, "integrations.vibe_model": true,
	"integrations.copilot_model": true, "integrations.dsh_model": true,
	"idle_timeout.idle_timeout_seconds": true, "sampling.max_context_window_policy": true,
	"integrations.splash_path": true, "integrations.splash_max_memory_gb": true, "integrations.splash_ssd_cache_gb": true,
}

// Clearable reports whether an empty value for path is sent as null, which
// unsets it, rather than refused.
func Clearable(path string) bool { return clearable[path] }

// enums are settings with a closed set of values (oMLX 0.8.6's own lists).
var enums = map[string][]string{
	"memory.memory_guard_tier":      {"safe", "balanced", "aggressive", "custom"},
	"server.log_level":              {"trace", "debug", "info", "warning", "error", "critical"},
	"server.sse_keepalive_mode":     {"chunk", "comment", "off"},
	"server.burst_decode_mode":      {"off", "light", "balanced", "aggressive"},
	"scheduler.prefill_priority":    {"context", "speed"},
	"claude_code.mode":              {"cloud", "local"},
	"integrations.splash_kv_format": {"int8", "bf16", "nvfp4"},
}

// Enum returns the allowed values for a setting, or nil.
func Enum(path string) []string { return enums[path] }

// Kind names the type an input for current is parsed as, for the prompt.
func Kind(current any) string {
	switch v := current.(type) {
	case bool:
		return "true/false"
	case float64:
		if v == math.Trunc(v) {
			return "whole number"
		}
		return "number"
	case []any:
		return "comma-separated list"
	case nil:
		return "text, number or true/false"
	}
	return "text"
}

// isFractional reports whether a setting is a real number even when its current
// value happens to be whole: JSON decoding makes the server's 1.0 the same
// float64 as 1, so "temperature is 1" must not make 0.7 a refused input.
func isFractional(path string) bool {
	leaf := path[strings.LastIndex(path, ".")+1:]
	switch leaf {
	case "temperature", "top_p", "repetition_penalty":
		return true
	}
	return strings.HasSuffix(leaf, "_gb")
}

// ParseSetting turns what was typed into a value of the same type as current, or says
// why it cannot. Nothing is sent to the server for input that fails here.
func ParseSetting(path string, current any, input string) (any, error) {
	in := strings.TrimSpace(input)
	if vals := enums[path]; vals != nil {
		for _, v := range vals {
			if strings.EqualFold(in, v) {
				return v, nil
			}
		}
		return nil, fmt.Errorf("%s must be one of: %s", path, strings.Join(vals, ", "))
	}
	switch cur := current.(type) {
	case bool:
		switch strings.ToLower(in) {
		case "true", "yes", "on", "1":
			return true, nil
		case "false", "no", "off", "0":
			return false, nil
		}
		return nil, fmt.Errorf("%s is on/off: type true or false", path)
	case float64:
		f, err := strconv.ParseFloat(in, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, fmt.Errorf("%s is a number", path)
		}
		if cur == math.Trunc(cur) && f != math.Trunc(f) && !isFractional(path) {
			return nil, fmt.Errorf("%s is a whole number", path)
		}
		return f, nil
	case []any:
		out := []any{}
		for _, p := range strings.Split(in, ",") {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
		return out, nil
	case nil:
		// Unset today: the type is whatever you typed.
		if in == "" {
			return nil, fmt.Errorf("%s is unset; type a value to set it", path)
		}
		switch strings.ToLower(in) {
		case "true":
			return true, nil
		case "false":
			return false, nil
		}
		if f, err := strconv.ParseFloat(in, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return f, nil
		}
		return in, nil
	}
	return in, nil
}

// EditBody builds the POST payload for one change, or says why it cannot be made.
func EditBody(path string, value any) (map[string]any, error) {
	field, ok := PostField(path)
	if !ok {
		return nil, fmt.Errorf("the server does not accept changes to %s", path)
	}
	if value == nil {
		return nil, fmt.Errorf("the API reads null as \"leave unchanged\", so %s cannot be cleared this way", path)
	}
	return map[string]any{field: value}, nil
}
