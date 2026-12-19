package omlx

// Ported from omlx-manager's cfgsnap tests (snapshot file storage left out:
// gateway42 keeps snapshots in its database).

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

// A trimmed copy of the real GET /admin/api/global-settings shape (oMLX 0.7.3):
// configuration, live statistics, derived fields, and secrets in two places.
const sample = `{
  "base_path": "/Users/u/.omlx",
  "server": {"host": "127.0.0.1", "port": 8000, "log_level": "info", "server_aliases": ["a", "b"]},
  "model": {"model_dir": "/m", "model_dirs": ["/m"], "effective_model_dirs": ["/m", "/x"], "model_fallback": false},
  "memory": {"prefill_memory_guard": true, "memory_guard_tier": "aggressive"},
  "cache": {"enabled": true, "ssd_cache_dir": "/c", "ssd_cache_auto_size_bytes": 99, "ssd_cache_unavailable": false, "hot_cache_max_size": "0"},
  "mcp": {"config_path": null, "expose_tools": true},
  "huggingface": {"endpoint": "", "hf_cache_enabled": true, "hf_cache_path": "/h"},
  "sampling": {"temperature": 0.6, "top_k": 20},
  "auth": {"api_key_set": true, "api_key": "sk-omlx-SECRET", "sub_keys": [{"key": "omlx-SECRET2", "name": "n"}]},
  "integrations": {"codex_model": null, "markitdown_enabled": true, "web_search_brave_api_key": "BSA-SECRET3", "web_search_provider": "ddgs"},
  "external_engines": {"splash": {"available": false}},
  "system": {"free_memory_bytes": 123, "memory_guard_preview": {"safe": {"reserve_bytes": 1}}},
  "idle_timeout": {"idle_timeout_seconds": null}
}`

func load(t *testing.T, js string) Flat {
	t.Helper()
	var raw map[string]any
	if err := json.Unmarshal([]byte(js), &raw); err != nil {
		t.Fatal(err)
	}
	return Normalize(raw)
}

func TestNormalizeKeepsConfigDropsTheRest(t *testing.T) {
	f := load(t, sample)
	for _, want := range []string{"server.host", "server.server_aliases", "sampling.temperature",
		"memory.prefill_memory_guard", "mcp.config_path", "integrations.web_search_provider"} {
		if _, ok := f[want]; !ok {
			t.Errorf("%s should be in the snapshot", want)
		}
	}
	for p := range f {
		for _, bad := range []string{"system.", "external_engines.", "auth.", "base_path"} {
			if strings.HasPrefix(p, bad) {
				t.Errorf("%s is not configuration and must be dropped", p)
			}
		}
	}
	for _, derived := range []string{"cache.ssd_cache_auto_size_bytes", "cache.ssd_cache_unavailable",
		"model.effective_model_dirs", "huggingface.hf_cache_path"} {
		if _, ok := f[derived]; ok {
			t.Errorf("%s is derived by the server and must be dropped", derived)
		}
	}
}

// No secret may survive normalisation, wherever it sits in the object.
func TestNormalizeRedactsSecretsEverywhere(t *testing.T) {
	f := load(t, sample)
	blob, _ := json.Marshal(f)
	for _, secret := range []string{"sk-omlx-SECRET", "omlx-SECRET2", "BSA-SECRET3"} {
		if strings.Contains(string(blob), secret) {
			t.Fatalf("secret %q leaked into the snapshot: %s", secret, blob)
		}
	}
	if f["integrations.web_search_brave_api_key"] != Redacted {
		t.Errorf("a secret outside auth should be marked redacted, got %v", f["integrations.web_search_brave_api_key"])
	}
	// An empty secret is simply unset, not something to hide.
	g := load(t, `{"integrations":{"web_search_brave_api_key":""}}`)
	if g["integrations.web_search_brave_api_key"] != "" {
		t.Errorf("an empty secret should stay empty, got %v", g["integrations.web_search_brave_api_key"])
	}
}

// Found by running against the real server: "max_tokens" contains "token" but
// is a count, not a credential. Redacting it made it unrestorable.
func TestCountsAreNotMistakenForSecrets(t *testing.T) {
	f := load(t, `{"sampling":{"max_tokens":262144,"top_k":20},
	  "integrations":{"web_search_max_results":3,"web_search_content_max_chars":20000,
	  "web_search_brave_api_key":"real","access_token":"t","db_password":"p","client_secret":"s"}}`)
	if f["sampling.max_tokens"] != 262144.0 {
		t.Errorf("max_tokens is a number, not a secret: %v", f["sampling.max_tokens"])
	}
	for _, p := range []string{"integrations.web_search_max_results", "integrations.web_search_content_max_chars"} {
		if f[p] == Redacted {
			t.Errorf("%s was redacted", p)
		}
	}
	for _, p := range []string{"integrations.web_search_brave_api_key", "integrations.access_token",
		"integrations.db_password", "integrations.client_secret"} {
		if f[p] != Redacted {
			t.Errorf("%s should be redacted, got %v", p, f[p])
		}
	}
}

// Also found against the real server: markitdown_expose_model ends in _model but
// is posted WITHOUT the integrations_ prefix.
func TestIntegrationFieldsPostedWithOrWithoutPrefix(t *testing.T) {
	cases := map[string]string{
		"integrations.markitdown_expose_model": "markitdown_expose_model",
		"integrations.markitdown_enabled":      "markitdown_enabled",
		"integrations.codex_model":             "integrations_codex_model",
		"integrations.openclaw_tools_profile":  "integrations_openclaw_tools_profile",
		"integrations.splash_kv_format":        "splash_kv_format",
		"integrations.web_search_provider":     "web_search_provider",
	}
	for path, want := range cases {
		if got, ok := PostField(path); !ok || got != want {
			t.Errorf("PostField(%q) = %q,%v want %q", path, got, ok, want)
		}
	}
	// A status the server reports but does not let you set.
	if _, ok := PostField("server.distributed_inference_active"); ok {
		t.Error("distributed_inference_active is read-only; only ..._enabled is writable")
	}
}

func TestDiff(t *testing.T) {
	a := Flat{"x": 1.0, "y": "old", "gone": true, "list": []any{"a"}}
	b := Flat{"x": 1.0, "y": "new", "added": 2.0, "list": []any{"a", "b"}}
	got := Diff(a, b)
	want := []Change{
		{"added", nil, 2.0, "added"},
		{"gone", true, nil, "removed"},
		{"list", []any{"a"}, []any{"a", "b"}, "changed"},
		{"y", "old", "new", "changed"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Diff =\n%+v\nwant\n%+v", got, want)
	}
	if len(Diff(a, a)) != 0 {
		t.Error("identical snapshots must have no differences")
	}
}

func TestPostFieldMapping(t *testing.T) {
	cases := map[string]string{
		"server.host":                       "host",
		"server.log_level":                  "log_level",
		"model.model_dir":                   "model_dir",
		"memory.prefill_memory_guard":       "memory_prefill_memory_guard", // GET and POST spell it differently
		"memory.memory_guard_tier":          "memory_guard_tier",
		"cache.enabled":                     "cache_enabled",
		"cache.ssd_cache_dir":               "ssd_cache_dir",
		"mcp.config_path":                   "mcp_config",
		"mcp.expose_tools":                  "mcp_expose_tools",
		"usage.usage_history":               "usage_history",
		"huggingface.endpoint":              "hf_endpoint",
		"huggingface.hf_cache_enabled":      "hf_cache_enabled",
		"modelscope.endpoint":               "ms_endpoint",
		"network.http_proxy":                "network_http_proxy",
		"sampling.temperature":              "sampling_temperature",
		"claude_code.opus_model":            "claude_code_opus_model",
		"integrations.codex_model":          "integrations_codex_model",
		"integrations.markitdown_enabled":   "markitdown_enabled",
		"integrations.web_search_provider":  "web_search_provider",
		"integrations.splash_kv_format":     "splash_kv_format",
		"ui.language":                       "ui_language",
		"idle_timeout.idle_timeout_seconds": "idle_timeout_seconds",
		"scheduler.max_concurrent_requests": "max_concurrent_requests",
	}
	for path, want := range cases {
		got, ok := PostField(path)
		if !ok || got != want {
			t.Errorf("PostField(%q) = %q,%v want %q", path, got, ok, want)
		}
	}
	for _, path := range []string{"cache.not_a_setting", "unknown.thing", "nodot", "mcp.other", "modelscope.other"} {
		if got, ok := PostField(path); ok {
			t.Errorf("PostField(%q) = %q, should not be writable", path, got)
		}
	}
}

// Every setting in a real snapshot is either mappable to a writable field or
// has a stated reason it is not; none may map to a field the server lacks.
func TestEverySampleSettingMapsOrIsExplained(t *testing.T) {
	f := load(t, sample)
	for p := range f {
		if name, ok := PostField(p); ok && !writable[name] {
			t.Errorf("%s maps to %s, which the server does not accept", p, name)
		}
	}
}

func TestRestorePlan(t *testing.T) {
	snap := load(t, sample)
	live := load(t, sample)
	live["sampling.temperature"] = 0.9
	live["memory.memory_guard_tier"] = "safe"
	live["server.port"] = 9000.0                                // never auto-restored
	live["integrations.web_search_brave_api_key"] = "different" // secret: never restored
	live["integrations.codex_model"] = "something"              // snapshot has null
	live["cache.brand_new_setting"] = true                      // gained after the snapshot

	body, apply, skipped := RestorePlan(snap, live)

	if got := body["sampling_temperature"]; got != 0.6 {
		t.Errorf("temperature should be restored to 0.6, got %v", got)
	}
	if got := body["memory_guard_tier"]; got != "aggressive" {
		t.Errorf("guard tier should be restored, got %v", got)
	}
	if len(body) != 2 || len(apply) != 2 {
		t.Errorf("exactly the two safe differences should be sent, got body=%v", body)
	}
	why := map[string]string{}
	for _, s := range skipped {
		why[s.Path] = s.Reason
	}
	for _, p := range []string{"server.port", "integrations.web_search_brave_api_key", "integrations.codex_model"} {
		if why[p] == "" {
			t.Errorf("%s must be reported as skipped with a reason, skipped=%v", p, skipped)
		}
	}
	if _, ok := why["cache.brand_new_setting"]; ok {
		t.Error("a setting the snapshot never had is left alone, not reported")
	}
	blob, _ := json.Marshal(body)
	if strings.Contains(string(blob), "different") || strings.Contains(string(blob), "SECRET") || strings.Contains(string(blob), Redacted) {
		t.Fatalf("a secret reached the restore payload: %s", blob)
	}
	for _, c := range apply {
		if c.Kind != "restore" {
			t.Errorf("apply entries are restores, got %+v", c)
		}
	}
}

func TestRestorePlanIsEmptyWhenNothingDiffers(t *testing.T) {
	f := load(t, sample)
	body, apply, skipped := RestorePlan(f, f)
	if len(body)+len(apply)+len(skipped) != 0 {
		t.Fatalf("a restore of identical settings must do nothing: %v %v %v", body, apply, skipped)
	}
}

func TestParseByCurrentType(t *testing.T) {
	cases := []struct {
		path    string
		current any
		in      string
		want    any
		errHas  string
	}{
		{"cache.enabled", true, "off", false, ""},
		{"cache.enabled", false, " YES ", true, ""},
		{"cache.enabled", true, "maybe", nil, "true or false"},
		{"sampling.temperature", 0.6, "0.8", 0.8, ""},
		{"sampling.temperature", 0.6, "hot", nil, "is a number"},
		{"scheduler.max_concurrent_requests", 8.0, "12", 12.0, ""},
		{"scheduler.max_concurrent_requests", 8.0, "12.5", nil, "whole number"},
		{"scheduler.max_concurrent_requests", 8.0, "NaN", nil, "is a number"},
		{"scheduler.max_concurrent_requests", 8.0, "Inf", nil, "is a number"},
		{"server.server_aliases", []any{"a"}, "x, y ,,z", []any{"x", "y", "z"}, ""},
		{"cache.ssd_cache_dir", "/old", "  /new/place ", "/new/place", ""},
		{"integrations.codex_model", nil, "gemma", "gemma", ""},
		{"integrations.codex_model", nil, "", nil, "unset"},
		{"integrations.x", nil, "true", true, ""},
		{"integrations.x", nil, "3", 3.0, ""},
	}
	for _, c := range cases {
		got, err := ParseSetting(c.path, c.current, c.in)
		if c.errHas != "" {
			if err == nil || !strings.Contains(err.Error(), c.errHas) {
				t.Errorf("ParseSetting(%s, %q) error = %v, want one containing %q", c.path, c.in, err, c.errHas)
			}
			continue
		}
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("ParseSetting(%s, %q) = %v, %v; want %v", c.path, c.in, got, err, c.want)
		}
	}
}

func TestParseEnums(t *testing.T) {
	if v, err := ParseSetting("memory.memory_guard_tier", "aggressive", " Safe "); err != nil || v != "safe" {
		t.Errorf("enum should match case-insensitively and return the canonical value: %v %v", v, err)
	}
	_, err := ParseSetting("memory.memory_guard_tier", "aggressive", "reckless")
	if err == nil || !strings.Contains(err.Error(), "safe, balanced, aggressive, custom") {
		t.Errorf("an unknown enum value must list the choices: %v", err)
	}
}

func TestEditableExcludesSecretsAndUnwritable(t *testing.T) {
	live := Flat{
		"sampling.temperature":                  0.6,
		"integrations.web_search_brave_api_key": Redacted,
		"server.distributed_inference_active":   false, // read-only
		"cache.enabled":                         true,
	}
	got := Editable(live)
	want := []string{"cache.enabled", "sampling.temperature"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Editable = %v, want %v", got, want)
	}
}

func TestRestartAndRisk(t *testing.T) {
	for _, p := range []string{"server.host", "server.port", "mcp.config_path", "memory.prefill_memory_guard", "cache.hot_cache_only", "cache.ane_compile_cache"} {
		if !NeedsRestart(p) {
			t.Errorf("%s needs a restart", p)
		}
	}
	if NeedsRestart("sampling.temperature") {
		t.Error("temperature applies live")
	}
	for _, p := range []string{"server.host", "server.port", "model.model_dir"} {
		if Risky(p) == "" {
			t.Errorf("%s should carry a warning", p)
		}
	}
	if Risky("sampling.top_k") != "" {
		t.Error("an ordinary setting has no warning")
	}
}

func TestClearable(t *testing.T) {
	for _, p := range []string{"claude_code.opus_model", "claude_code.sonnet_model", "claude_code.haiku_model",
		"integrations.codex_model", "integrations.opencode_model", "integrations.openclaw_model", "integrations.hermes_model",
		"integrations.pi_model", "integrations.vibe_model", "integrations.copilot_model", "integrations.dsh_model",
		"idle_timeout.idle_timeout_seconds", "sampling.max_context_window_policy",
		"integrations.splash_path", "integrations.splash_max_memory_gb", "integrations.splash_ssd_cache_gb"} {
		if !Clearable(p) {
			t.Errorf("%s is cleared with null", p)
		}
	}
	for _, p := range []string{"sampling.max_tokens", "server.host"} {
		if Clearable(p) {
			t.Errorf("%s must not be cleared", p)
		}
	}
}

func TestEditBody(t *testing.T) {
	b, err := EditBody("memory.prefill_memory_guard", false)
	if err != nil || !reflect.DeepEqual(b, map[string]any{"memory_prefill_memory_guard": false}) {
		t.Errorf("the GET path must be mapped to the POST field: %v %v", b, err)
	}
	if _, err := EditBody("server.distributed_inference_active", true); err == nil {
		t.Error("a read-only setting cannot be edited")
	}
	if _, err := EditBody("cache.enabled", nil); err == nil || !strings.Contains(err.Error(), "leave unchanged") {
		t.Errorf("null cannot be sent as a value: %v", err)
	}
}

func TestKind(t *testing.T) {
	for in, want := range map[string]string{"": "text"} {
		if Kind(in) != want {
			t.Errorf("Kind(%q) = %q", in, Kind(in))
		}
	}
	if Kind(true) != "true/false" || Kind(3.0) != "whole number" || Kind(0.5) != "number" ||
		Kind([]any{}) != "comma-separated list" || Kind(nil) == "" {
		t.Error("Kind labels wrong")
	}
}

func normalizeJSON(t *testing.T, js string) Flat {
	t.Helper()
	var raw map[string]any
	if err := json.Unmarshal([]byte(js), &raw); err != nil {
		t.Fatal(err)
	}
	return Normalize(raw)
}

func assertNoSecret(t *testing.T, f Flat, secrets ...string) {
	t.Helper()
	blob, _ := json.Marshal(f)
	for _, s := range secrets {
		if strings.Contains(string(blob), s) {
			t.Errorf("secret %q leaked into the snapshot: %s", s, blob)
		}
	}
}

// Lists stay whole when flattened, so a secret inside an object inside a list
// is not reached by the path-based name check unless the list is walked.
func TestNormalizeRedactsSecretsInsideLists(t *testing.T) {
	f := normalizeJSON(t, `{"integrations":{"hooks":[{"name":"a","api_key":"LEAK-LIST-1"},
	  {"name":"b","nested":{"password":"LEAK-LIST-2"}}]}}`)
	assertNoSecret(t, f, "LEAK-LIST-1", "LEAK-LIST-2")
	hooks, ok := f["integrations.hooks"].([]any)
	if !ok || len(hooks) != 2 {
		t.Fatalf("the list itself must survive redaction: %v", f["integrations.hooks"])
	}
	if hooks[0].(map[string]any)["name"] != "a" {
		t.Errorf("non-secret fields of a list element must be kept: %v", hooks[0])
	}
}

// Names a secret goes by that the end-anchored pattern did not know.
func TestNormalizeRedactsMoreSecretNames(t *testing.T) {
	f := normalizeJSON(t, `{"integrations":{
	  "aws_secret_key":"LEAK-A","signing_private_key":"LEAK-B","storage_access_key":"LEAK-C",
	  "web_api_keys":["LEAK-D","LEAK-E"],"x-api-key":"LEAK-F","db_passphrase":"LEAK-G",
	  "api_key_set":true,"hf_cache_enabled":true}}`)
	assertNoSecret(t, f, "LEAK-A", "LEAK-B", "LEAK-C", "LEAK-D", "LEAK-E", "LEAK-F", "LEAK-G")
	if f["integrations.api_key_set"] != true || f["integrations.hf_cache_enabled"] != true {
		t.Errorf("flags that merely mention a key must stay readable: %v", f)
	}
}

// A secret whose own key name is innocent but which sits under a secret-named
// parent ("secrets": {"brave": "..."}).
func TestNormalizeRedactsUnderSecretNamedParent(t *testing.T) {
	f := normalizeJSON(t, `{"integrations":{"api_keys":{"brave":"LEAK-P1"},"credentials":{"user":"u","token":"LEAK-P2"}}}`)
	assertNoSecret(t, f, "LEAK-P1", "LEAK-P2")
}

// A proxy URL with a password in it is a credential even though no key name
// says so.
func TestNormalizeRedactsPasswordInURL(t *testing.T) {
	f := normalizeJSON(t, `{"network":{"http_proxy":"http://bob:LEAK-URL@proxy.corp:3128",
	  "https_proxy":"https://proxy.corp:3128","no_proxy":"localhost,127.0.0.1",
	  "ca_bundle":"/etc/ssl/ca.pem"}}`)
	assertNoSecret(t, f, "LEAK-URL")
	if f["network.https_proxy"] != "https://proxy.corp:3128" || f["network.no_proxy"] != "localhost,127.0.0.1" {
		t.Errorf("URLs without a password must be kept: %v", f)
	}
}

// The server reports "temperature": 1.0 and JSON decoding makes that the same
// float64 as the integer 1, so a fractional value must still be accepted for
// settings that are genuinely fractional.
func TestParseFractionAllowedForFloatSettingsAtWholeValue(t *testing.T) {
	for _, path := range []string{
		"sampling.temperature", "sampling.top_p", "sampling.repetition_penalty",
		"memory.memory_guard_custom_ceiling_gb",
	} {
		got, err := ParseSetting(path, 1.0, "0.7")
		if err != nil || got != 0.7 {
			t.Errorf("ParseSetting(%s, current 1, %q) = %v, %v; want 0.7", path, "0.7", got, err)
		}
		if got, err := ParseSetting(path, 0.0, "0.25"); err != nil || got != 0.25 {
			t.Errorf("ParseSetting(%s, current 0, %q) = %v, %v; want 0.25", path, "0.25", got, err)
		}
	}
	// A count must still refuse a fraction.
	if _, err := ParseSetting("scheduler.max_concurrent_requests", 8.0, "2.5"); err == nil {
		t.Error("a whole-number setting must refuse 2.5")
	}
}

// A setting that is unset takes whatever you type, but NaN and Inf are not
// values: JSON cannot carry them, so the POST would fail to encode.
func TestParseUnsetSettingRefusesNonFiniteNumbers(t *testing.T) {
	for _, in := range []string{"nan", "NaN", "inf", "-Inf", "Infinity"} {
		got, err := ParseSetting("integrations.codex_model", nil, in)
		if err != nil {
			continue
		}
		if f, ok := got.(float64); ok && (math.IsNaN(f) || math.IsInf(f, 0)) {
			t.Errorf("ParseSetting(unset, %q) = %v: a non-finite number cannot be sent as JSON", in, got)
		}
	}
}

// A rollback never moves the server's bind address or port on its own.
func TestRestorePlanSkipsBinding(t *testing.T) {
	body, apply, skipped := RestorePlan(Flat{"server.port": 8000.0}, Flat{"server.port": 8001.0})
	if len(body) != 0 || len(apply) != 0 || len(skipped) != 1 || skipped[0].Path != "server.port" || skipped[0].Reason == "" {
		t.Errorf("body %v apply %v skipped %v", body, apply, skipped)
	}
}

// TestRestorePlanNeverWritesSecrets: a snapshot taken while a secret was empty
// must not blank the key set since (the preview would show blank → blank).
func TestRestorePlanNeverWritesSecrets(t *testing.T) {
	snap := Flat{"integrations.web_search_brave_api_key": "", "integrations.proxy.api_keys.x": ""}
	live := Flat{"integrations.web_search_brave_api_key": Redacted, "integrations.proxy.api_keys.x": Redacted}
	body, apply, skipped := RestorePlan(snap, live)
	if len(body) != 0 || len(apply) != 0 || len(skipped) != 2 {
		t.Errorf("body %v apply %v skipped %v", body, apply, skipped)
	}
}

func TestNormalizeRedactsSecrets(t *testing.T) {
	f := Normalize(map[string]any{
		"integrations": map[string]any{"web_search_brave_api_key": "abc", "markitdown_enabled": true},
		"auth":         map[string]any{"api_key": "main", "sub_keys": []any{map[string]any{"key": "k"}}},
	})
	if f["integrations.web_search_brave_api_key"] != Redacted || f["integrations.markitdown_enabled"] != true {
		t.Errorf("flat = %v", f)
	}
	for p := range f {
		if strings.HasPrefix(p, "auth.") {
			t.Errorf("auth path kept: %s", p)
		}
	}
}

// TestRestorePlanSkipsBindingByField: whatever path posts as host or port
// is binding, not only server.host and server.port.
func TestRestorePlanSkipsBindingByField(t *testing.T) {
	for _, p := range []string{"scheduler.port", "model.host"} {
		f, ok := PostField(p)
		if !ok || (f != "port" && f != "host") {
			t.Fatalf("%s posts as %q (%v); pick a path that maps to host/port", p, f, ok)
		}
		body, apply, skipped := RestorePlan(Flat{p: 1.0}, Flat{p: 2.0})
		if len(body) != 0 || len(apply) != 0 || len(skipped) != 1 {
			t.Errorf("%s: body %v apply %v skipped %v", p, body, apply, skipped)
		}
	}
}

// TestClearSSDCacheWaitsLonger: oMLX deletes the files inside the request, so
// a large cache needs longer than the usual 15 s before gateway42 gives up.
func TestClearSSDCacheWaitsLonger(t *testing.T) {
	if clearSSDTimeout < time.Minute {
		t.Errorf("Delete SSD cache gives up after %s", clearSSDTimeout)
	}
	saved := clearSSDTimeout
	t.Cleanup(func() { clearSSDTimeout = saved })
	clearSSDTimeout = 50 * time.Millisecond
	f := catchAll(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(time.Second):
		case <-r.Context().Done():
		}
		w.Write([]byte(`{"status":"ok","total_deleted":1}`))
	})
	if _, err := ClearSSDCache(context.Background(), adapter(f, "k")); err == nil {
		t.Error("the delete's own limit is not used")
	}
}
