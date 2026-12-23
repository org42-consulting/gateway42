package web

import (
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gateway42/internal/engine"
)

// Tests for the Claude Desktop 3P config export under Registered clients:
// handleDesktopConfig (GET /admin/desktop-config/{uid}).

func getDesktopConfig(t *testing.T, uid string) *httptest.ResponseRecorder {
	t.Helper()
	r := requestWithSession(t, http.MethodGet, "/admin/desktop-config/"+uid, map[interface{}]interface{}{"admin": true})
	r.Host = "gw.example:7000"
	rec := httptest.NewRecorder()
	setupRouter().ServeHTTP(rec, r)
	return rec
}

func TestDesktopConfigExport(t *testing.T) {
	withSessionStore(t)
	withKeyCipherTestDB(t)
	initTemplates()
	fake := &fakeEngine{raw: []map[string]interface{}{
		// A big local model with no tier label: Sonnet-class by its window.
		{"id": "big-model", "max_model_len": float64(1310720)},
		// oMLX labels its Claude Desktop aliases with the tier they stand in
		// for; that label wins over the window heuristic.
		{"id": "small-model", "anthropic_family_tier": "haiku"},
	}}
	useEngines(t, []engine.Config{{ID: 1, Name: "e1", Type: engine.TypeOpenAICompat, BaseURL: "http://fake"}},
		map[int]engine.Engine{1: fake})
	if err := st.CreateUser("my agent", "hk_agentkey", 10); err != nil {
		t.Fatal(err)
	}

	rec := getDesktopConfig(t, "1")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, `filename="claude-desktop-my-agent.json"`) {
		t.Errorf("Content-Disposition = %q", cd)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store (the body holds a key)", cc)
	}

	var got desktopConfig
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, rec.Body.String())
	}
	if got.InferenceProvider != "gateway" {
		t.Errorf("inferenceProvider = %q, want gateway", got.InferenceProvider)
	}
	if got.InferenceGatewayBaseURL != "http://gw.example:7000" {
		t.Errorf("baseUrl = %q, want scheme://host with no path", got.InferenceGatewayBaseURL)
	}
	// Claude Desktop drops a non-loopback http:// base URL, so the exported
	// config follows the scheme the admin's browser used: https:// from the
	// dashboard's own HTTPS, http:// only from a plain-HTTP connection.
	r2 := requestWithSession(t, http.MethodGet, "/admin/desktop-config/1", map[interface{}]interface{}{"admin": true})
	r2.Host = "gw.example:7000"
	r2.TLS = &tls.ConnectionState{}
	rec2 := httptest.NewRecorder()
	setupRouter().ServeHTTP(rec2, r2)
	var gotTLS desktopConfig
	if err := json.Unmarshal(rec2.Body.Bytes(), &gotTLS); err != nil {
		t.Fatalf("not JSON over TLS: %v", err)
	}
	if gotTLS.InferenceGatewayBaseURL != "https://gw.example:7000" {
		t.Errorf("baseUrl over TLS = %q, want https://", gotTLS.InferenceGatewayBaseURL)
	}
	if got.InferenceGatewayApiKey != "hk_agentkey" {
		t.Errorf("apiKey = %q, want the client's key", got.InferenceGatewayApiKey)
	}
	// First entry is the default model; the tier label beats the heuristic.
	// The route name is Claude-shaped (the app rejects other names), the
	// local model ID rides along as the picker label.
	if len(got.InferenceModels) != 2 {
		t.Fatalf("models = %+v, want two", got.InferenceModels)
	}
	if got.InferenceModels[0] != (desktopModel{Name: "gw42-sonnet-big-model", BehavesAs: "claude-sonnet-5", LabelOverride: "big-model"}) {
		t.Errorf("big-model entry = %+v, want a sonnet route labelled big-model", got.InferenceModels[0])
	}
	if got.InferenceModels[1] != (desktopModel{Name: "gw42-haiku-small-model", BehavesAs: "claude-haiku-5", LabelOverride: "small-model"}) {
		t.Errorf("small-model entry = %+v, want the engine's tier", got.InferenceModels[1])
	}
}

// A small model with no tier label gets the haiku mapping: the app already
// assumes 200K for an unmapped ID, so only a >= 200K window earns sonnet.
func TestDesktopBehavesAs(t *testing.T) {
	cases := []struct {
		raw  map[string]interface{}
		want string
	}{
		{map[string]interface{}{"max_model_len": float64(1000000)}, "claude-sonnet-5"},
		{map[string]interface{}{"context_length": float64(200000)}, "claude-sonnet-5"},
		{map[string]interface{}{"max_model_len": float64(32768)}, "claude-haiku-5"},
		{map[string]interface{}{}, "claude-haiku-5"},
		{map[string]interface{}{"anthropic_family_tier": "opus"}, "claude-opus-5"},
		{map[string]interface{}{"anthropic_family_tier": " Opus "}, "claude-opus-5"},
		// A tier the mapping does not know falls through to the heuristic.
		{map[string]interface{}{"anthropic_family_tier": "qwen", "max_model_len": float64(65536)}, "claude-haiku-5"},
	}
	for _, c := range cases {
		if got := desktopBehavesAs(c.raw); got != c.want {
			t.Errorf("desktopBehavesAs(%v) = %q, want %q", c.raw, got, c.want)
		}
	}
}

// A key issued before keys were stored cannot be exported: the admin is sent
// back with a flash naming the fix, and no file is produced.
func TestDesktopConfigLegacyKey(t *testing.T) {
	withSessionStore(t)
	withTestDB(t) // no cipher: nothing stored
	initTemplates()
	if err := st.CreateUser("old", "hk_old", 10); err != nil {
		t.Fatal(err)
	}
	rec := getDesktopConfig(t, "1")
	if rec.Code != http.StatusFound {
		t.Fatalf("status %d, want a redirect", rec.Code)
	}
	if f := flashesFrom(t, rec); !strings.Contains(f, "New API Key") {
		t.Errorf("flash = %q, want it to say to issue a new key", f)
	}
	if strings.Contains(rec.Body.String(), "hk_") {
		t.Error("response leaks a key")
	}
}

func TestDesktopConfigRequiresAdmin(t *testing.T) {
	withSessionStore(t)
	withKeyCipherTestDB(t)
	if err := st.CreateUser("agent", "hk_agentkey", 10); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	setupRouter().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/desktop-config/1", nil))
	if rec.Code != http.StatusFound || strings.Contains(rec.Body.String(), "hk_agentkey") {
		t.Fatalf("anonymous request: status %d, body %q", rec.Code, rec.Body.String())
	}
}

// No reachable engine means no models: the admin is sent back with a flash
// rather than a config with an empty picker.
func TestDesktopConfigNoEngines(t *testing.T) {
	withSessionStore(t)
	withKeyCipherTestDB(t)
	initTemplates()
	useEngines(t, nil, nil)
	if err := st.CreateUser("agent", "hk_agentkey", 10); err != nil {
		t.Fatal(err)
	}
	rec := getDesktopConfig(t, "1")
	if rec.Code != http.StatusFound {
		t.Fatalf("status %d, want a redirect", rec.Code)
	}
	if f := flashesFrom(t, rec); !strings.Contains(f, "No engine is reachable") {
		t.Errorf("flash = %q, want it to name the unreachable engines", f)
	}
}

func TestClientsPageHasDesktopButton(t *testing.T) {
	withSessionStore(t)
	withKeyCipherTestDB(t)
	initTemplates()
	if err := st.CreateUser("agent", "hk_agentkey", 10); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	setupRouter().ServeHTTP(rec, requestWithSession(t, http.MethodGet, "/admin/clients", map[interface{}]interface{}{"admin": true}))
	body := rec.Body.String()
	if !strings.Contains(body, `href="/admin/desktop-config/1"`) {
		t.Fatalf("Clients page lacks the Claude Desktop config action (status %d)", rec.Code)
	}
	if !strings.Contains(body, `aria-label="Claude Desktop config for agent"`) {
		t.Error("the Claude Desktop action has no aria-label")
	}
	// The icon it references must be defined on the page.
	if !strings.Contains(body, `<symbol id="i-claude"`) {
		t.Error("icon i-claude is not defined on the page")
	}
}
