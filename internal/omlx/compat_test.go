package omlx

import (
	"gateway42/internal/engine"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Payload shapes recorded from MTPLX 2.13 (trimmed to the fields used; the
// real /health and /metrics turns carry hundreds more).
const (
	mtplxHealthJSON = `{"ok":true,"model":"mtplx-inkling-2-mini","generation_mode":"mtp",
		"active_requests":1,"requests_completed":41,"requests_cancelled":2,
		"idle_seconds":0.02,"last_request_at":1796377219.95,"context_window":1048576,
		"chip":"Apple M4 Max","unified_memory_bytes":137438953472,
		"thermal_pressure":{"level":"nominal","available":true},
		"startup":{"started_at":1796376215.16,"pid":38479},
		"memory_plan":{"usable_bytes":96636764160,"model_weights_bytes":20161820584},
		"metal_memory_caps":{"memory_limit_bytes":96636764160}}`
	mtplxMetricsJSON = `{"latest":{"prompt_tokens":17,"cached_tokens":0,"completion_tokens":16,
		"prefill_tok_s":53.3,"decode_tok_s":74.5,"ttft_s":0.366,"accepted_drafts":11,"drafted_tokens":13,
		"finish_reason":"length","completed_at_s":1796377219.95,"active_memory_bytes":20330174232,"peak_memory_bytes":21722934356},
		"recent":[
		{"prompt_tokens":1000,"cached_tokens":800,"completion_tokens":200,"prefill_tok_s":400,"decode_tok_s":60,
		 "ttft_s":0.5,"accepted_drafts":30,"drafted_tokens":40,"finish_reason":"stop","completed_at_s":1796377100.0,
		 "active_memory_bytes":20400000000,"peak_memory_bytes":22000000000},
		{"prompt_tokens":17,"cached_tokens":0,"completion_tokens":16,"prefill_tok_s":53.3,"decode_tok_s":74.5,
		 "ttft_s":0.366,"accepted_drafts":11,"drafted_tokens":13,"finish_reason":"length","completed_at_s":1796377219.95,
		 "active_memory_bytes":20330174232,"peak_memory_bytes":21722934356}],
		"tool_parse_counters":{"tool_parse_success":0}}`
	compatModelsJSON = `{"object":"list","data":[{"id":"mtplx-inkling-2-mini","object":"model","owned_by":"mtplx","context_length":1048576}]}`
)

// compatServer serves routes from a path→body map; a missing path is a 404.
// When key is set, /v1/models and /metrics require it.
func compatServer(t *testing.T, key string, routes map[string]string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := routes[r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"detail":"Not Found"}`))
			return
		}
		if key != "" && r.URL.Path != "/health" && r.Header.Get("Authorization") != "Bearer "+key {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func compatAdapter(url, key string) *engine.OpenAICompatAdapter {
	return engine.NewAdapter(engine.Config{ID: 2, Name: "mtplx", Type: engine.TypeOpenAICompat, BaseURL: url, APIKey: key}, 2)
}

func near(a, b float64) bool { return math.Abs(a-b) < 0.01 }

func TestCompatSnapshotMTPLX(t *testing.T) {
	srv := compatServer(t, "", map[string]string{
		"/health": mtplxHealthJSON, "/metrics": mtplxMetricsJSON, "/v1/models": compatModelsJSON,
	})
	o := CompatSnapshot(t.Context(), 2, "mtplx", compatAdapter(srv.URL, ""))

	if o.State != StateRunning || o.Kind != KindOpenAICompat || o.Server != "MTPLX" || o.EngineName != "mtplx" {
		t.Fatalf("headline = %q %q %q %q", o.State, o.Kind, o.Server, o.EngineName)
	}
	if o.Active != 1 {
		t.Errorf("Active = %d, want 1", o.Active)
	}
	if want := time.Since(time.Unix(1796376215, 0)).Seconds(); math.Abs(o.UptimeSeconds-want) > 5 {
		t.Errorf("UptimeSeconds = %v, want ≈ %v", o.UptimeSeconds, want)
	}
	// Averages over the recorded turns: tok/s are means, cache hits are
	// cached / prompt tokens over the window.
	if !o.RatesKnown || !near(o.GenTPS, 67.25) || !near(o.PrefillTPS, 226.65) {
		t.Errorf("rates = %v gen %v prefill %v", o.RatesKnown, o.GenTPS, o.PrefillTPS)
	}
	if !near(o.CachePct, 800.0*100/1017) {
		t.Errorf("CachePct = %v", o.CachePct)
	}
	// Memory: the latest turn's active memory against MLX's memory limit.
	if o.MemUsed != 20330174232 || o.MemCeiling != 96636764160 || o.Mem != MemOK {
		t.Errorf("mem = %d / %d %s", o.MemUsed, o.MemCeiling, o.Mem)
	}
	if len(o.Models) != 1 || o.Models[0].ID != "mtplx-inkling-2-mini" || o.Models[0].Active != 1 {
		t.Fatalf("models = %+v", o.Models)
	}
	if o.Device == nil || o.Device.ChipName != "Apple M4 Max" || o.Device.MemoryGB != 128 {
		t.Errorf("device = %+v", o.Device)
	}
	tr := o.Turns
	if tr == nil {
		t.Fatal("Turns = nil")
	}
	if tr.Count != 2 || tr.Completed != 41 || tr.Cancelled != 2 || !tr.CountsKnown {
		t.Errorf("turn counts = %+v", tr)
	}
	if !near(tr.AvgTTFT, 0.433) || !near(tr.AcceptPct, 41.0*100/53) {
		t.Errorf("avg ttft %v accept %v", tr.AvgTTFT, tr.AcceptPct)
	}
	if tr.GenerationMode != "mtp" || tr.ContextWindow != 1048576 || tr.Thermal != "nominal" {
		t.Errorf("runtime = %q %d %q", tr.GenerationMode, tr.ContextWindow, tr.Thermal)
	}
	if tr.ContextLabel() != "1M" || (&TurnStats{ContextWindow: 131072}).ContextLabel() != "128K" || (&TurnStats{ContextWindow: 4000}).ContextLabel() != "4000" {
		t.Errorf("ContextLabel = %q", tr.ContextLabel())
	}
	l := tr.Last
	if l == nil || l.PromptTokens != 17 || l.CompletionTokens != 16 || !near(l.DecodeTPS, 74.5) || !near(l.TTFT, 0.366) ||
		l.FinishReason != "length" || l.PeakMemory != 21722934356 || l.At.Unix() != 1796377219 {
		t.Errorf("last = %+v", l)
	}
	if len(o.Checks) != 3 {
		t.Fatalf("checks = %+v", o.Checks)
	}
	for _, c := range o.Checks {
		if !c.OK {
			t.Errorf("check %s failed: %+v", c.Path, c)
		}
	}
	if len(o.Errors) != 0 {
		t.Errorf("errors = %v", o.Errors)
	}
}

// A plain OpenAI-compatible server (vLLM, llama.cpp…): /health answers
// without JSON, /metrics is Prometheus text. It is running with its models
// listed, no rates, and the routes it lacks are not shown as failures.
func TestCompatSnapshotPlainServer(t *testing.T) {
	srv := compatServer(t, "sk-x", map[string]string{
		"/health":    "",
		"/metrics":   "# HELP vllm:num_requests_running\nvllm:num_requests_running 0\n",
		"/v1/models": `{"data":[{"id":"llama-3-8b"},{"id":"qwen3-8b"}]}`,
	})
	o := CompatSnapshot(t.Context(), 2, "vllm", compatAdapter(srv.URL, "sk-x"))
	if o.State != StateRunning || o.Server != "" || o.RatesKnown || o.Turns != nil || o.Device != nil {
		t.Fatalf("overview = %+v", o)
	}
	if len(o.Models) != 2 || o.Models[0].ID != "llama-3-8b" || !o.Models[0].Listed {
		t.Errorf("models = %+v", o.Models)
	}
	if len(o.Errors) != 0 {
		t.Errorf("errors = %v", o.Errors)
	}

	// No /health or /metrics at all: those checks are left out, not failed.
	srv = compatServer(t, "", map[string]string{"/v1/models": `{"data":[{"id":"m"}]}`})
	o = CompatSnapshot(t.Context(), 2, "bare", compatAdapter(srv.URL, ""))
	if o.State != StateRunning || len(o.Checks) != 1 || o.Checks[0].Path != "/v1/models" {
		t.Errorf("bare = %q %+v", o.State, o.Checks)
	}
}

func TestCompatSnapshotKeyRejected(t *testing.T) {
	srv := compatServer(t, "sk-right", map[string]string{"/health": mtplxHealthJSON, "/v1/models": compatModelsJSON})
	o := CompatSnapshot(t.Context(), 2, "mtplx", compatAdapter(srv.URL, "sk-wrong"))
	if o.State != StateAuth {
		t.Errorf("State = %q, want auth", o.State)
	}
}

func TestCompatSnapshotDown(t *testing.T) {
	srv := compatServer(t, "", nil)
	url := srv.URL
	srv.Close()
	o := CompatSnapshot(t.Context(), 2, "gone", compatAdapter(url, ""))
	if o.State != StateDown || o.Errors["status"] == "" {
		t.Errorf("down = %q %v", o.State, o.Errors)
	}
}

// The cache reads an OpenAI-compatible engine with CompatSnapshot.
func TestCacheUsesCompatSnapshot(t *testing.T) {
	srv := compatServer(t, "", map[string]string{"/health": mtplxHealthJSON, "/v1/models": compatModelsJSON})
	o := NewCache(time.Second).Get(t.Context(), 2, "mtplx", compatAdapter(srv.URL, ""))
	if o.Kind != KindOpenAICompat || o.State != StateRunning {
		t.Errorf("cached = %q %q", o.Kind, o.State)
	}
}
