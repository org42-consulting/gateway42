package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"gateway42/internal/auth"
	"gateway42/internal/engine"
	"gateway42/internal/store"
)

// Tests for the OpenCode config export under Registered Clients:
// handleOpenCodeConfig (GET /admin/opencode-config/{uid}).

// withKeyCipherTestDB is withTestDB with API key encryption on.
func withKeyCipherTestDB(t *testing.T) {
	t.Helper()
	withTestDB(t) // installs cleanup that restores the package vars
	c, err := auth.NewKeyCipher([]byte("test-secret"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(store.Options{DBPath: filepath.Join(t.TempDir(), "gateway.db"), MaxMsgLen: cfg.MaxMsgLen, KeyCipher: c})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	st, db, dbRead = s, s.DB(), s.ReadDB()
	useEngines(t, nil, nil)
}

func getOpenCodeConfig(t *testing.T, uid string) *httptest.ResponseRecorder {
	t.Helper()
	r := requestWithSession(t, http.MethodGet, "/admin/opencode-config/"+uid, map[interface{}]interface{}{"admin": true})
	r.Host = "gw.example:7000"
	rec := httptest.NewRecorder()
	setupRouter().ServeHTTP(rec, r)
	return rec
}

func TestOpenCodeConfigExport(t *testing.T) {
	withSessionStore(t)
	withKeyCipherTestDB(t)
	initTemplates()
	fake := &fakeEngine{raw: []map[string]interface{}{
		{"id": "big-model", "max_model_len": float64(131072), "vision": true},
		{"id": "small-model"},
		{"id": "omlx-vlm", "model_type": "vlm"},
	}}
	useEngines(t, []engine.Config{{ID: 1, Name: "e1", Type: engine.TypeOpenAICompat, BaseURL: "http://fake"}},
		map[int]engine.Engine{1: fake})
	if err := st.CreateUser("my agent", "hk_agentkey", 10); err != nil {
		t.Fatal(err)
	}

	rec := getOpenCodeConfig(t, "1")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, `filename="opencode-my-agent.json"`) {
		t.Errorf("Content-Disposition = %q", cd)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store (the body holds a key)", cc)
	}

	var got opencodeConfig
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, rec.Body.String())
	}
	p, ok := got.Providers["gateway42"]
	if !ok {
		t.Fatalf("no gateway42 provider: %s", rec.Body.String())
	}
	if p.Settings.APIKey != "hk_agentkey" {
		t.Errorf("apiKey = %q, want the client's key", p.Settings.APIKey)
	}
	if p.Settings.BaseURL != "http://gw.example:7000/v1" {
		t.Errorf("baseURL = %q", p.Settings.BaseURL)
	}
	if got.Model != "gateway42/big-model" {
		t.Errorf("model = %q, want the first model", got.Model)
	}
	big, small := p.Models["big-model"], p.Models["small-model"]
	if big.Limit == nil || big.Limit.Context != 131072 || big.Limit.Output != 32768 {
		t.Errorf("big-model limit = %+v, want context 131072, output 32768", big.Limit)
	}
	if strings.Join(big.Capabilities.Input, ",") != "text,image" {
		t.Errorf("big-model input = %v, want text,image", big.Capabilities.Input)
	}
	if in := p.Models["omlx-vlm"].Capabilities.Input; strings.Join(in, ",") != "text,image" {
		t.Errorf("oMLX vlm input = %v, want text,image", in)
	}
	if small.Name != "small-model" || small.Limit != nil || strings.Join(small.Capabilities.Input, ",") != "text" {
		t.Errorf("small-model = %+v, want text only and no limit", small)
	}
}

// A key issued before keys were stored cannot be exported: the admin is sent
// back with a flash naming the fix, and no file is produced.
func TestOpenCodeConfigLegacyKey(t *testing.T) {
	withSessionStore(t)
	withTestDB(t) // no cipher: nothing stored
	initTemplates()
	if err := st.CreateUser("old", "hk_old", 10); err != nil {
		t.Fatal(err)
	}
	rec := getOpenCodeConfig(t, "1")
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

func TestOpenCodeConfigRequiresAdmin(t *testing.T) {
	withSessionStore(t)
	withKeyCipherTestDB(t)
	if err := st.CreateUser("agent", "hk_agentkey", 10); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	setupRouter().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/admin/opencode-config/1", nil))
	if rec.Code != http.StatusFound || strings.Contains(rec.Body.String(), "hk_agentkey") {
		t.Fatalf("anonymous request: status %d, body %q", rec.Code, rec.Body.String())
	}
}

func TestDashboardHasOpenCodeButton(t *testing.T) {
	withSessionStore(t)
	withKeyCipherTestDB(t)
	initTemplates()
	if err := st.CreateUser("agent", "hk_agentkey", 10); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	setupRouter().ServeHTTP(rec, requestWithSession(t, http.MethodGet, "/admin/clients", map[interface{}]interface{}{"admin": true}))
	body := rec.Body.String()
	if !strings.Contains(body, `href="/admin/opencode-config/1"`) {
		t.Fatalf("Clients page lacks the OpenCode config action (status %d)", rec.Code)
	}
	// The row actions are icon-only, so each must carry its name for screen
	// readers, and every icon it references must be defined on the page.
	for _, label := range []string{"Update rate limit for agent", "Set token quota for agent", "New API key for agent", "OpenCode config for agent", "Export CSV for agent", "Delete agent"} {
		if !strings.Contains(body, `aria-label="`+label+`"`) {
			t.Errorf("row action %q has no aria-label", label)
		}
	}
	for _, id := range []string{"i-check", "i-key-new", "i-file-code", "i-file-table", "i-trash"} {
		if !strings.Contains(body, `<symbol id="`+id+`"`) || !strings.Contains(body, `href="#`+id+`"`) {
			t.Errorf("icon %s is not both defined and used", id)
		}
	}
}
