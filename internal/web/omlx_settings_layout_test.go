package web

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"gateway42/internal/omlx"
)

// fullSettings is a trimmed oMLX 0.8.6 global-settings answer with one value
// for every setting the layout names, the two ui settings it hides, and the
// auth and system sections that never show.
const fullSettings = `{
 "server": {"host": "127.0.0.1", "port": 8000, "log_level": "info", "max_audio_upload_size": "100MB",
  "server_aliases": [], "sse_keepalive_mode": "chunk", "burst_decode_mode": "off", "gpu_keep_warm_interval": 0,
  "preserve_mid_system_cache": true, "distributed_inference_enabled": false, "auto_start_on_launch": false},
 "model": {"model_dirs": [], "model_dir": "", "model_fallback": false, "hide_helper_models": true},
 "huggingface": {"hf_cache_enabled": false, "endpoint": "https://huggingface.co"},
 "modelscope": {"endpoint": "https://modelscope.cn"},
 "memory": {"prefill_memory_guard": true, "memory_guard_tier": "balanced", "memory_guard_custom_ceiling_gb": null},
 "scheduler": {"max_concurrent_requests": 8, "embedding_batch_size": 32, "chunked_prefill": true,
  "prefill_priority": "context", "decode_fairness": true},
 "idle_timeout": {"idle_timeout_seconds": null},
 "cache": {"enabled": true, "hot_cache_max_size": "0", "hot_cache_only": false, "ssd_cache_dir": "/Volumes/ssd/cache",
  "ssd_cache_max_size": "auto", "hot_cache_write_through": false, "ane_compile_cache": true, "initial_cache_blocks": 256,
  "gdn_snapshot_storage": "ssd", "gdn_ssd_split_enabled": false, "gdn_ssd_pending_max_size": "1GB", "gdn_sidecar_precision": "bf16"},
 "sampling": {"max_context_window_policy": null, "max_context_window": 32768, "max_tokens": 32768, "temperature": 0.6,
  "top_p": 0.95, "top_k": 0, "repetition_penalty": 1.0},
 "claude_code": {"mode": "cloud", "opus_model": null, "sonnet_model": null, "haiku_model": null, "desktop_enabled": false},
 "integrations": {"codex_model": null, "opencode_model": null, "openclaw_model": null, "openclaw_tools_profile": "coding",
  "hermes_model": null, "pi_model": null, "vibe_model": null, "copilot_model": null, "dsh_model": null,
  "markitdown_enabled": true, "markitdown_expose_model": false, "markitdown_max_file_size_mb": 50,
  "markitdown_max_files_per_request": 10, "markitdown_pdf_processing_engine": "markitdown",
  "web_search_provider": "ddgs", "web_search_ddgs_backends": "", "web_search_brave_api_key": "", "web_search_searxng_url": "",
  "web_search_max_results": 5, "web_search_content_mode": "snippet", "web_search_content_truncate": true,
  "web_search_content_max_chars": 4000, "splash_path": null, "splash_kv_format": "int8", "splash_max_memory_gb": null,
  "splash_ssd_cache_gb": null, "splash_ane_prefill": false},
 "mcp": {"config_path": "", "expose_tools": true},
 "usage": {"usage_history": true},
 "network": {"http_proxy": "", "https_proxy": "", "no_proxy": "", "ca_bundle": ""},
 "ui": {"language": "en", "dashboard_layout": "default"},
 "auth": {"api_key": "main-secret"},
 "system": {"total_memory": 1}
}`

func flatOf(t *testing.T, js string) omlx.Flat {
	t.Helper()
	var raw map[string]any
	if err := json.Unmarshal([]byte(js), &raw); err != nil {
		t.Fatal(err)
	}
	return omlx.Normalize(raw)
}

// fieldOf finds the field for path in secs.
func fieldOf(t *testing.T, secs []ConfigSection, path string) ConfigField {
	t.Helper()
	for _, s := range secs {
		for _, f := range s.Fields {
			if f.Path == path {
				return f
			}
		}
	}
	t.Fatalf("no field %s", path)
	return ConfigField{}
}

func sectionOf(secs []ConfigSection, id string) (ConfigSection, bool) {
	for _, s := range secs {
		if s.ID == id {
			return s, true
		}
	}
	return ConfigSection{}, false
}

func TestOMLXLayoutPathsAreEditable(t *testing.T) {
	for _, s := range omlxLayout {
		for _, r := range s.Rows {
			if _, ok := omlx.PostField(r.Path); !ok {
				t.Errorf("%s: %s is not a setting gateway42 can save", s.ID, r.Path)
			}
		}
	}
}

func TestConfigSectionsFollowOMLX(t *testing.T) {
	secs := buildConfigSections(flatOf(t, fullSettings), nil, true)
	var ids []string
	for _, s := range secs {
		ids = append(ids, s.ID)
		for _, f := range s.Fields {
			if strings.HasPrefix(f.Path, "ui.") {
				t.Errorf("%s shows", f.Path)
			}
		}
	}
	want := []string{"server", "model", "resources", "cache", "sampling", "apps", "markitdown", "websearch", "splash", "mcp", "usage", "network", "advanced"}
	if !reflect.DeepEqual(ids, want) {
		t.Fatalf("sections %v, want %v", ids, want)
	}
	adv := secs[len(secs)-1].Fields
	if last := adv[len(adv)-1].Path; last != "cache.gdn_sidecar_precision" {
		t.Errorf("Advanced ends with %s, want cache.gdn_sidecar_precision (no unnamed settings)", last)
	}
	f := secs[0].Fields[0]
	if f.Label != "Listen on" || f.Control != "select" || !f.Restart || !strings.Contains(f.Risky, "locks out gateway42") {
		t.Errorf("first server row %+v", f)
	}
	if !secs[0].Restart || secs[0].Title != "Server" || secs[0].Icon == "" {
		t.Errorf("server section %+v", secs[0])
	}
	if s, _ := sectionOf(secs, "usage"); s.Restart {
		t.Error("usage history needs no restart")
	}
	port := fieldOf(t, secs, "server.port")
	if port.ID != "server-port" || !strings.Contains(port.Find, "server.port") || !strings.Contains(port.Find, "the engine") || !strings.Contains(port.Find, "server") {
		t.Errorf("port row ID %q Find %q", port.ID, port.Find)
	}
	ceiling := fieldOf(t, secs, "memory.memory_guard_custom_ceiling_gb")
	if ceiling.Control != "number" || ceiling.Unit != "GB" || ceiling.Placeholder != "None" {
		t.Errorf("custom ceiling %+v", ceiling)
	}
	if g := fieldOf(t, secs, "cache.enabled"); g.Control != "switch" || g.Hint == "" {
		t.Errorf("prompt cache %+v", g)
	}
}

func TestUnknownSettingGoesLastInAdvanced(t *testing.T) {
	flat := flatOf(t, fullSettings)
	flat["server.brand_new_knob"] = true
	secs := buildConfigSections(flat, nil, true)
	adv, _ := sectionOf(secs, "advanced")
	// server.brand_new_knob has no POST field today, so it is not editable:
	// the fallback only takes what gateway42 can save.
	for _, f := range adv.Fields {
		if f.Path == "server.brand_new_knob" {
			t.Error("a setting gateway42 cannot save must not show")
		}
	}
	// A setting gateway42 can save that the table does not name (as when a
	// newer oMLX adds one) lands last, under a tidied name.
	saved := omlxLayout
	t.Cleanup(func() { omlxLayout = saved })
	omlxLayout = layoutWithout(saved, "scheduler.decode_fairness")
	adv, _ = sectionOf(buildConfigSections(flat, nil, true), "advanced")
	last := adv.Fields[len(adv.Fields)-1]
	if last.Path != "scheduler.decode_fairness" || last.Label != "Decode fairness" || last.Control != "switch" {
		t.Errorf("unnamed setting %+v", last)
	}
}

// layoutWithout returns layout without the row for path.
func layoutWithout(layout []sectionSpec, path string) []sectionSpec {
	out := make([]sectionSpec, len(layout))
	for i, s := range layout {
		var rows []settingSpec
		for _, r := range s.Rows {
			if r.Path != path {
				rows = append(rows, r)
			}
		}
		s.Rows = rows
		out[i] = s
	}
	return out
}

func TestSectionLeftOutWhenEmpty(t *testing.T) {
	flat := flatOf(t, fullSettings)
	delete(flat, "usage.usage_history")
	if _, ok := sectionOf(buildConfigSections(flat, nil, true), "usage"); ok {
		t.Error("a section with no settings shows")
	}
}

func onOption(f ConfigField) []ConfigOption {
	var on []ConfigOption
	for _, o := range f.Options {
		if o.On {
			on = append(on, o)
		}
	}
	return on
}

func TestOptionKeepsCurrentValue(t *testing.T) {
	flat := flatOf(t, fullSettings)
	flat["server.host"] = "192.168.1.5"
	flat["idle_timeout.idle_timeout_seconds"] = float64(7200)
	flat["integrations.web_search_content_mode"] = "weird"
	secs := buildConfigSections(flat, nil, true)

	host := fieldOf(t, secs, "server.host")
	if on := onOption(host); len(on) != 1 || on[0] != (ConfigOption{Value: "192.168.1.5", Label: "192.168.1.5", On: true}) || host.Initial != `"192.168.1.5"` {
		t.Errorf("host options %+v initial %s", host.Options, host.Initial)
	}
	idle := fieldOf(t, secs, "idle_timeout.idle_timeout_seconds")
	if on := onOption(idle); len(on) != 1 || on[0] != (ConfigOption{Value: "7200", Label: "7200 seconds", On: true}) {
		t.Errorf("idle options %+v", idle.Options)
	}
	mode := fieldOf(t, secs, "integrations.web_search_content_mode")
	if mode.Control != "choice" {
		t.Errorf("content mode control %q", mode.Control)
	}
	if on := onOption(mode); len(on) != 1 || on[0] != (ConfigOption{Value: "weird", Label: "weird", On: true}) {
		t.Errorf("content mode options %+v", mode.Options)
	}

	flat["idle_timeout.idle_timeout_seconds"] = nil
	idle = fieldOf(t, buildConfigSections(flat, nil, true), "idle_timeout.idle_timeout_seconds")
	if on := onOption(idle); len(on) != 1 || on[0] != (ConfigOption{Value: "", Label: "Never", On: true}) || idle.Initial != `""` || len(idle.Options) != 6 {
		t.Errorf("idle unset: options %+v initial %s", idle.Options, idle.Initial)
	}
}

func TestModelControl(t *testing.T) {
	flat := flatOf(t, fullSettings)
	flat["claude_code.opus_model"] = "gone"
	f := fieldOf(t, buildConfigSections(flat, []string{"a", "b"}, true), "claude_code.opus_model")
	want := []ConfigOption{{Value: "", Label: "Not set"}, {Value: "a", Label: "a"}, {Value: "b", Label: "b"}, {Value: "gone", Label: "gone (not on this server)", On: true}}
	if f.Control != "model" || !reflect.DeepEqual(f.Options, want) || f.Initial != `"gone"` {
		t.Errorf("model row %q %+v %s", f.Control, f.Options, f.Initial)
	}
	if f := fieldOf(t, buildConfigSections(flat, nil, false), "claude_code.opus_model"); f.Control != "text" || f.Value != "gone" {
		t.Errorf("without a model list: %q %q", f.Control, f.Value)
	}
}

// TestRedactedValueStaysSecret: a proxy address with a password in it is
// redacted, so its row is a password box whatever the table says.
func TestRedactedValueStaysSecret(t *testing.T) {
	flat := flatOf(t, fullSettings)
	flat["network.http_proxy"] = omlx.Redacted
	if f := fieldOf(t, buildConfigSections(flat, nil, true), "network.http_proxy"); f.Control != "secret" || f.Kind != "secret" {
		t.Errorf("redacted proxy: control %q kind %q", f.Control, f.Kind)
	}
}

func TestClearableSendsNull(t *testing.T) {
	body, paths, err := configChanges(omlx.Flat{"claude_code.opus_model": "a"}, map[string]any{"claude_code.opus_model": ""})
	if v, ok := body["claude_code_opus_model"]; err != nil || !ok || v != nil || len(paths) != 1 {
		t.Errorf("clearing a model: %v %v %v", body, paths, err)
	}
	body, _, err = configChanges(omlx.Flat{"claude_code.opus_model": nil}, map[string]any{"claude_code.opus_model": ""})
	if err != nil || len(body) != 0 {
		t.Errorf("already unset: %v %v", body, err)
	}
	body, _, err = configChanges(omlx.Flat{"sampling.max_tokens": float64(32768)}, map[string]any{"sampling.max_tokens": ""})
	if err == nil || len(body) != 0 {
		t.Errorf("an empty longest reply must be refused: %v %v", body, err)
	}
}

func TestNewEnumsRefused(t *testing.T) {
	flat := omlx.Flat{"server.burst_decode_mode": "off", "server.log_level": "info"}
	if _, _, err := configChanges(flat, map[string]any{"server.burst_decode_mode": "turbo"}); err == nil {
		t.Error("burst decode mode turbo accepted")
	}
	body, _, err := configChanges(flat, map[string]any{"server.log_level": "trace"})
	if err != nil || body["log_level"] != "trace" {
		t.Errorf("log level trace: %v %v", body, err)
	}
}

func TestSettingLabel(t *testing.T) {
	if l := settingLabel("server.port"); l != "Port" {
		t.Errorf("server.port is %q", l)
	}
	if l := settingLabel("server.some_new_setting"); l != "Some new setting" {
		t.Errorf("unnamed setting is %q", l)
	}
}

func TestOMLXSectionLinks(t *testing.T) {
	l := omlxSectionLinks()
	if len(l) != 13 || l[0].ID != "server" || l[0].Title != "Server" || l[12].ID != "advanced" {
		t.Errorf("section links %+v", l)
	}
	if templateFuncs["omlxSections"] == nil {
		t.Error("templates cannot list the sections")
	}
}

// TestJSONAttrKeepsHTMLCharacters: the script compares JSON.stringify of the
// control's value with data-initial, and JSON.stringify leaves & < > as they
// are: so must data-initial, or an unchanged URL with a query counts as an
// unsaved change.
func TestJSONAttrKeepsHTMLCharacters(t *testing.T) {
	if got := jsonAttr("http://searx.local/?a=1&b=<2>"); got != `"http://searx.local/?a=1&b=<2>"` {
		t.Errorf("jsonAttr = %s", got)
	}
	if got := jsonAttr(nil); got != "null" {
		t.Errorf("jsonAttr(nil) = %s", got)
	}
}

// TestBoolValueIsASwitch: a true/false value read as anything but a switch
// would be sent as false on the next save, whatever the table says.
func TestBoolValueIsASwitch(t *testing.T) {
	flat := flatOf(t, fullSettings)
	flat["cache.hot_cache_max_size"] = true // a text row in the table
	if f := fieldOf(t, buildConfigSections(flat, nil, true), "cache.hot_cache_max_size"); f.Control != "switch" || f.Kind != "bool" {
		t.Errorf("bool value in a text row: control %q kind %q", f.Control, f.Kind)
	}
}

// TestRefusalsUseNames: the card shows names, not code paths, so a refused
// value is explained by name.
func TestRefusalsUseNames(t *testing.T) {
	flat := omlx.Flat{"sampling.temperature": 0.6, "sampling.max_tokens": float64(32768), "server.log_level": "info"}
	for in, want := range map[string]string{
		`{"sampling.temperature":"0,7"}`: "Temperature is a number",
		`{"sampling.max_tokens":""}`:     "Longest reply cannot be left empty",
		`{"server.log_level":"loud"}`:    "Log level must be one of: trace",
	} {
		var ch map[string]any
		json.Unmarshal([]byte(in), &ch)
		_, _, err := configChanges(flat, ch)
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "sampling.") || strings.Contains(err.Error(), "server.") {
			t.Errorf("%s: %v, want %q", in, err, want)
		}
	}
}
