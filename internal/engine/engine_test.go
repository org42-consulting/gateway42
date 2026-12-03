package engine

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// legacyOllamaEndpoint is how the migration rebuilds an Ollama engine's URL,
// exactly as the removed Ollama adapter did.
func TestLegacyOllamaEndpoint(t *testing.T) {
	for _, tc := range []struct {
		name string
		cfg  Config
		want string
	}{
		{"port from config", Config{BaseURL: "http://10.0.0.5", Port: 11500}, "http://10.0.0.5:11500"},
		{"default port", Config{BaseURL: "http://10.0.0.5"}, "http://10.0.0.5:11434"},
		{"port already in URL is not doubled", Config{BaseURL: "http://10.0.0.5:11434", Port: 11434}, "http://10.0.0.5:11434"},
		{"URL port wins over config port", Config{BaseURL: "http://10.0.0.5:9999", Port: 11434}, "http://10.0.0.5:9999"},
		{"trailing slash", Config{BaseURL: "http://localhost/", Port: 11434}, "http://localhost:11434"},
		{"missing scheme", Config{BaseURL: "127.0.0.1", Port: 11434}, "http://127.0.0.1:11434"},
		{"https kept", Config{BaseURL: "https://ollama.example", Port: 443}, "https://ollama.example:443"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := legacyOllamaEndpoint(tc.cfg); got != tc.want {
				t.Errorf("legacyOllamaEndpoint(%+v) = %q, want %q", tc.cfg, got, tc.want)
			}
		})
	}
}

// Engines saved with the removed Ollama type become OpenAI-compatible engines
// on Ollama's /v1 endpoint; others are left alone.
func TestMigrateLegacyEngines(t *testing.T) {
	withRegistry(t)
	if err := reg.settings.SetSetting("engines", `[
		{"id":1,"name":"old","type":"ollama","base_url":"http://10.0.0.5","port":11500},
		{"id":2,"name":"omlx","type":"omlx","base_url":"http://127.0.0.1:8000","api_key":"k"}]`); err != nil {
		t.Fatal(err)
	}
	n, err := reg.MigrateLegacy()
	if err != nil || n != 1 {
		t.Fatalf("migrated %d, %v; want 1", n, err)
	}
	engines, _ := reg.Load()
	if e := engines[0]; e.Type != TypeOpenAICompat || e.BaseURL != "http://10.0.0.5:11500/v1" || e.Port != 0 {
		t.Errorf("migrated engine = %+v", e)
	}
	if e := engines[1]; e.Type != TypeOMLX || e.BaseURL != "http://127.0.0.1:8000" || e.APIKey != "k" {
		t.Errorf("oMLX engine changed: %+v", e)
	}
	if n, err := reg.MigrateLegacy(); n != 0 || err != nil {
		t.Errorf("second run migrated %d, %v; want a no-op", n, err)
	}
	if _, err := reg.NewEngine(engines[0]); err != nil {
		t.Errorf("migrated engine does not load: %v", err)
	}
}

func TestOMLXEngineType(t *testing.T) {
	withRegistry(t)
	a := &OpenAICompatAdapter{cfg: Config{Type: TypeOMLX}}
	if a.Type() != TypeOMLX || !IsOMLX(a) {
		t.Errorf("oMLX adapter type = %q", a.Type())
	}
	b := &OpenAICompatAdapter{cfg: Config{Type: TypeOpenAICompat}}
	if b.Type() != TypeOpenAICompat || IsOMLX(b) {
		t.Errorf("compat adapter type = %q", b.Type())
	}
	if _, err := reg.NewEngine(Config{Type: "ollama"}); err == nil {
		t.Error("the removed ollama type must not load unmigrated")
	}
}

func TestOMLXEngineSelection(t *testing.T) {
	engines := []Config{
		{ID: 1, Name: "compat", Type: TypeOpenAICompat},
		{ID: 2, Name: "mac-a", Type: TypeOMLX},
		{ID: 3, Name: "mac-b", Type: TypeOMLX},
	}
	adapters := map[int]Engine{}
	for _, e := range engines {
		adapters[e.ID] = &OpenAICompatAdapter{cfg: e}
	}
	withRegistry(t).SetEngines(engines, adapters)

	if a := reg.OMLXEngine(3); a == nil || a.Name() != "mac-b" {
		t.Errorf("reg.OMLXEngine(3) = %v, want mac-b", a)
	}
	if a := reg.OMLXEngine(0); a == nil || a.Name() != "mac-a" {
		t.Errorf("reg.OMLXEngine(0) = %v, want the first oMLX engine", a)
	}
	// An explicit choice that does not exist must not fall back: that is how
	// a download or delete lands on the wrong host.
	if a := reg.OMLXEngine(99); a != nil {
		t.Errorf("reg.OMLXEngine(99) = %v, want nil", a)
	}
	// Nor may it resolve to a non-oMLX engine.
	if a := reg.OMLXEngine(1); a != nil {
		t.Errorf("reg.OMLXEngine(1) = %v, want nil for an OpenAI-compatible engine", a)
	}
}

func TestUpstreamTimeoutConfigurable(t *testing.T) {
	if d := New(Options{}).UpstreamChatTimeout(); d != 600*time.Second {
		t.Errorf("default = %v, want 10m", d)
	}
	reg := New(Options{UpstreamTimeoutSec: 1800})
	if d := reg.UpstreamChatTimeout(); d != 30*time.Minute {
		t.Errorf("1800 = %v", d)
	}
	// The adapters the registry builds carry the same bound into Chat and
	// PostJSON.
	e, err := reg.NewEngine(Config{Type: TypeOMLX})
	if err != nil {
		t.Fatal(err)
	}
	if d := e.(*OpenAICompatAdapter).chatTimeout(); d != 30*time.Minute {
		t.Errorf("adapter timeout = %v, want the registry's 30m", d)
	}
}

// Non-streaming calls must not inherit the 30s header limit: an engine sends
// a non-streaming answer's headers only when the answer is complete.
func TestCompletionClientHasNoHeaderTimeout(t *testing.T) {
	if got := CompletionClient.Transport.(*http.Transport).ResponseHeaderTimeout; got != 0 {
		t.Errorf("completion client header timeout = %v, want none", got)
	}
	if sharedTransport.ResponseHeaderTimeout == 0 {
		t.Error("the shared (streaming) transport lost its header timeout")
	}
}

func TestOpenAICompatBaseURLWithOrWithoutV1(t *testing.T) {
	srv := newCompatUpstream(t)
	for _, base := range []string{
		srv.URL,
		srv.URL + "/",
		srv.URL + "/v1",
		srv.URL + "/v1/",
	} {
		t.Run(base, func(t *testing.T) {
			a := &OpenAICompatAdapter{cfg: Config{Type: TypeOpenAICompat, BaseURL: base}}
			if up, err := a.Status(); !up || err != nil {
				t.Errorf("Status() = (%v, %v), want reachable", up, err)
			}
			models, err := a.ListModels()
			if err != nil || len(models) != 1 {
				t.Errorf("ListModels() = (%v, %v), want the one model", models, err)
			}
		})
	}
}

// A path prefix in front of /v1 (a reverse proxy mounting the engine under
// /openai, say) is part of the address and must survive.
func TestOpenAICompatBaseURLKeepsPathPrefix(t *testing.T) {
	a := &OpenAICompatAdapter{cfg: Config{BaseURL: "http://proxy/openai/v1"}}
	if got, want := a.Upstream("/v1/chat/completions"), "http://proxy/openai/v1/chat/completions"; got != want {
		t.Errorf("upstream = %q, want %q", got, want)
	}
}

// newCompatUpstream serves only the real paths, so a doubled /v1 shows up as
// a 404 rather than being silently tolerated.
func newCompatUpstream(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"object":"list","data":[{"id":"qwen3-8b","object":"model"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}
func TestUpstreamErrMessageShapes(t *testing.T) {
	for body, want := range map[string]string{
		`{"error":{"message":"bad tool","type":"invalid_request_error"}}`: "bad tool",                          // OpenAI-style
		`{"error":"model not found"}`:                                     "model not found",                   // Ollama
		`{"detail":"Prompt is too long: 10 tokens > 5"}`:                  "Prompt is too long: 10 tokens > 5", // FastAPI
		"plain text\nerror":                                               "plain text error",
	} {
		if got := upstreamErrMessage(strings.NewReader(body)); got != want {
			t.Errorf("upstreamErrMessage(%s) = %q, want %q", body, got, want)
		}
	}
}
